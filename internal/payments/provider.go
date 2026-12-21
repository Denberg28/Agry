package payments

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Denberg28/Agry/internal/domain"
)

// Payments — Provider-Independent Gateway Architecture
// Isolates Agry POS from any specific payment processor so PayMongo, Maya, Xendit,
// local sandbox, and offline cash can be swapped or combined without changing POS logic.
// Security invariants:
// 1. Server-side verification or cryptographically signed webhooks are required to mark PAID.
// 2. Never store raw card numbers, CVVs, or card authentication secrets.
// 3. Offline Cash remains 100% available when internet/gateways are offline.

const (
	ProviderCash     = "cash"
	ProviderSandbox  = "sandbox"
	ProviderPayMongo = "paymongo"
	ProviderMaya     = "maya"
	ProviderXendit   = "xendit"

	DefaultSessionTTL = 10 * time.Minute
	MaxSessionTTL     = 60 * time.Minute
	MinSessionTTL     = 60 * time.Second
)

// ProviderCapabilities describes what a payment provider supports.
type ProviderCapabilities struct {
	Name             string   `json:"name"`
	DisplayName      string   `json:"display_name"`
	Online           bool     `json:"online"`
	Sandbox          bool     `json:"sandbox"`
	Configured       bool     `json:"configured"`
	Available        bool     `json:"available"`
	StatusMessage    string   `json:"status_message,omitempty"`
	SupportedMethods []string `json:"supported_methods"`
	SupportsQR       bool     `json:"supports_qr"`
	SupportsRefunds  bool     `json:"supports_refunds"`
	SupportsWebhooks bool     `json:"supports_webhooks"`
}

// CreateSessionRequest is passed to a Provider adapter to open a checkout/QR session.
type CreateSessionRequest struct {
	IdempotencyKey string
	OrderID        int64
	QueueNumber    string
	StoreName      string
	AmountCents    int64
	Currency       string
	PaymentMethod  string
	Description    string
	ReturnURL      string
	ExpiresAt      time.Time
}

// CreateSessionResult is returned by a Provider adapter when a session is created.
type CreateSessionResult struct {
	Status            domain.PaymentTxStatus
	ProviderSessionID string
	ProviderPaymentID string
	ProviderReference string
	CheckoutURL       string
	QRPayload         string
	ExpiresAt         time.Time
	PaidAt            time.Time
}

// VerifyResult represents the authoritative server-side payment status from the provider.
type VerifyResult struct {
	Status            domain.PaymentTxStatus
	ProviderPaymentID string
	ProviderReference string
	PaidAmountCents   int64
	FailureReason     string
	PaidAt            time.Time
}

// WebhookEvent is the normalized, cryptographically verified event parsed from a provider webhook.
type WebhookEvent struct {
	Provider          string
	EventID           string
	EventType         string
	ProviderSessionID string
	ProviderPaymentID string
	ProviderReference string
	Status            domain.PaymentTxStatus
	AmountCents       int64
	FailureReason     string
	PaidAt            time.Time
}

// RefundRequest requests a full or partial provider refund in exact integer centavos.
type RefundRequest struct {
	IdempotencyKey    string
	PaymentID         int64
	ProviderPaymentID string
	ProviderReference string
	AmountCents       int64
	Currency          string
	Reason            string
}

// RefundResult reports the authoritative provider refund outcome.
type RefundResult struct {
	ProviderRefundID string
	Status           string // SUCCEEDED, PENDING, FAILED
	FailureReason    string
}

// Provider is the single authoritative interface implemented by every payment gateway adapter.
type Provider interface {
	Name() string
	Capabilities(offlineMode bool) ProviderCapabilities
	CreateSession(ctx context.Context, req CreateSessionRequest) (CreateSessionResult, error)
	VerifyPayment(ctx context.Context, tx domain.PaymentTransaction) (VerifyResult, error)
	VerifyAndParseWebhook(ctx context.Context, headers http.Header, rawBody []byte) (WebhookEvent, error)
	RefundPayment(ctx context.Context, req RefundRequest) (RefundResult, error)
}

// GatewayConfig holds environment-sourced provider credentials (never persisted in plain SQLite or UI).
type GatewayConfig struct {
	OfflineMode          bool
	EnableSandbox        bool
	SandboxWebhookSecret string

	PayMongoSecretKey     string
	PayMongoWebhookSecret string
	PayMongoAPIBase       string

	MayaPublicKey     string
	MayaSecretKey     string
	MayaWebhookSecret string
	MayaAPIBase       string

	XenditSecretKey     string
	XenditCallbackToken string
	XenditAPIBase       string
}

// ConfigFromEnv loads payment gateway settings from environment variables.
// Sandbox mode defaults to ON when no live gateway secret key is configured so local
// Windows POS installs and QA runs can test dynamic QR, webhooks, and refunds safely offline.
func ConfigFromEnv() GatewayConfig {
	cfg := GatewayConfig{
		OfflineMode:           parseEnvBool("AGRY_OFFLINE_MODE", false),
		SandboxWebhookSecret:  strings.TrimSpace(os.Getenv("AGRY_SANDBOX_WEBHOOK_SECRET")),
		PayMongoSecretKey:     strings.TrimSpace(os.Getenv("AGRY_PAYMONGO_SECRET_KEY")),
		PayMongoWebhookSecret: strings.TrimSpace(os.Getenv("AGRY_PAYMONGO_WEBHOOK_SECRET")),
		PayMongoAPIBase:       strings.TrimSpace(os.Getenv("AGRY_PAYMONGO_API_BASE")),
		MayaPublicKey:         strings.TrimSpace(os.Getenv("AGRY_MAYA_PUBLIC_KEY")),
		MayaSecretKey:         strings.TrimSpace(os.Getenv("AGRY_MAYA_SECRET_KEY")),
		MayaWebhookSecret:     strings.TrimSpace(os.Getenv("AGRY_MAYA_WEBHOOK_SECRET")),
		MayaAPIBase:           strings.TrimSpace(os.Getenv("AGRY_MAYA_API_BASE")),
		XenditSecretKey:       strings.TrimSpace(os.Getenv("AGRY_XENDIT_SECRET_KEY")),
		XenditCallbackToken:   strings.TrimSpace(os.Getenv("AGRY_XENDIT_CALLBACK_TOKEN")),
		XenditAPIBase:         strings.TrimSpace(os.Getenv("AGRY_XENDIT_API_BASE")),
	}
	hasLive := cfg.PayMongoSecretKey != "" || cfg.MayaSecretKey != "" || cfg.XenditSecretKey != ""
	cfg.EnableSandbox = parseEnvBool("AGRY_PAYMENT_SANDBOX", !hasLive)
	return cfg
}

func parseEnvBool(key string, def bool) bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv(key)))
	switch v {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return def
	}
}

// Registry manages configured payment providers and enforces offline-mode gating.
type Registry struct {
	mu          sync.RWMutex
	offlineMode bool
	providers   map[string]Provider
}

// NewRegistry creates a provider registry populated from GatewayConfig.
func NewRegistry(cfg GatewayConfig) *Registry {
	r := &Registry{
		offlineMode: cfg.OfflineMode,
		providers:   make(map[string]Provider),
	}
	r.Register(NewCashAdapter())
	if cfg.EnableSandbox {
		r.Register(NewSandboxAdapter(cfg.SandboxWebhookSecret))
	}
	r.Register(NewPayMongoAdapter(cfg.PayMongoSecretKey, cfg.PayMongoWebhookSecret, cfg.PayMongoAPIBase))
	r.Register(NewMayaAdapter(cfg.MayaPublicKey, cfg.MayaSecretKey, cfg.MayaWebhookSecret, cfg.MayaAPIBase))
	r.Register(NewXenditAdapter(cfg.XenditSecretKey, cfg.XenditCallbackToken, cfg.XenditAPIBase))
	return r
}

func (r *Registry) Register(p Provider) {
	if p == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.providers[strings.ToLower(strings.TrimSpace(p.Name()))] = p
}

func (r *Registry) SetOfflineMode(offline bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.offlineMode = offline
}

func (r *Registry) IsOfflineMode() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.offlineMode
}

func (r *Registry) Get(name string) (Provider, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.providers[strings.ToLower(strings.TrimSpace(name))]
	return p, ok
}

// Resolve selects a provider explicitly by name or automatically for a requested payment method.
func (r *Registry) Resolve(providerName, method string) (Provider, error) {
	r.mu.RLock()
	offline := r.offlineMode
	r.mu.RUnlock()

	m := strings.ToUpper(strings.TrimSpace(method))
	name := strings.ToLower(strings.TrimSpace(providerName))

	if name != "" {
		p, ok := r.Get(name)
		if !ok {
			return nil, fmt.Errorf("%w: unknown payment provider %q", domain.ErrInvalidInput, name)
		}
		caps := p.Capabilities(offline)
		if !caps.Available {
			return nil, fmt.Errorf("%w: %s (%s)", domain.ErrPaymentUnavailable, caps.DisplayName, caps.StatusMessage)
		}
		if !containsMethod(caps.SupportedMethods, m) {
			return nil, fmt.Errorf("%w: provider %s does not support payment method %s", domain.ErrInvalidInput, caps.Name, m)
		}
		return p, nil
	}

	// Automatic selection: offline cash/voucher always route to CashAdapter.
	if m == domain.MethodCash || m == domain.MethodVoucher {
		p, _ := r.Get(ProviderCash)
		return p, nil
	}

	// Prefer configured live gateways in priority order, then local sandbox.
	priority := []string{ProviderPayMongo, ProviderMaya, ProviderXendit, ProviderSandbox}
	for _, cand := range priority {
		p, ok := r.Get(cand)
		if !ok {
			continue
		}
		caps := p.Capabilities(offline)
		if caps.Available && containsMethod(caps.SupportedMethods, m) {
			return p, nil
		}
	}
	if offline {
		return nil, fmt.Errorf("%w: offline mode active — online methods (%s) are disabled; accept CASH instead", domain.ErrPaymentUnavailable, m)
	}
	return nil, fmt.Errorf("%w: no configured online gateway available for %s", domain.ErrPaymentUnavailable, m)
}

// ListCapabilities returns deterministic status for every registered provider.
func (r *Registry) ListCapabilities() []ProviderCapabilities {
	r.mu.RLock()
	offline := r.offlineMode
	list := make([]ProviderCapabilities, 0, len(r.providers))
	for _, p := range r.providers {
		list = append(list, p.Capabilities(offline))
	}
	r.mu.RUnlock()

	order := map[string]int{
		ProviderCash:     0,
		ProviderPayMongo: 1,
		ProviderMaya:     2,
		ProviderXendit:   3,
		ProviderSandbox:  4,
	}
	sort.Slice(list, func(i, j int) bool {
		oi, okI := order[list[i].Name]
		oj, okJ := order[list[j].Name]
		if okI && okJ && oi != oj {
			return oi < oj
		}
		return list[i].Name < list[j].Name
	})
	return list
}

func containsMethod(methods []string, target string) bool {
	for _, m := range methods {
		if strings.EqualFold(m, target) {
			return true
		}
	}
	return false
}
