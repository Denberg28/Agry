package payments

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/Denberg28/Agry/internal/domain"
)

// CashAdapter handles always-available offline CASH and VOUCHER settlements.
// Guarantees local Windows drive-thru sales never stall during internet or gateway outages.
type CashAdapter struct{}

func NewCashAdapter() *CashAdapter {
	return &CashAdapter{}
}

func (c *CashAdapter) Name() string {
	return ProviderCash
}

func (c *CashAdapter) Capabilities(_ bool) ProviderCapabilities {
	return ProviderCapabilities{
		Name:             ProviderCash,
		DisplayName:      "Cash / Counter (Offline)",
		Online:           false,
		Sandbox:          false,
		Configured:       true,
		Available:        true,
		StatusMessage:    "Always available offline",
		SupportedMethods: []string{domain.MethodCash, domain.MethodVoucher},
		SupportsQR:       false,
		SupportsRefunds:  true,
		SupportsWebhooks: false,
	}
}

func (c *CashAdapter) CreateSession(_ context.Context, req CreateSessionRequest) (CreateSessionResult, error) {
	now := time.Now().UTC()
	ref := fmt.Sprintf("CASH-%d-%d", req.OrderID, now.Unix())
	return CreateSessionResult{
		Status:            domain.TxStatusPaid,
		ProviderSessionID: ref,
		ProviderPaymentID: ref,
		ProviderReference: ref,
		PaidAt:            now,
	}, nil
}

func (c *CashAdapter) VerifyPayment(_ context.Context, tx domain.PaymentTransaction) (VerifyResult, error) {
	return VerifyResult{
		Status:            tx.Status,
		ProviderPaymentID: tx.ProviderPaymentID,
		ProviderReference: tx.ProviderReference,
		PaidAmountCents:   tx.AmountCents,
	}, nil
}

func (c *CashAdapter) VerifyAndParseWebhook(_ context.Context, _ http.Header, _ []byte) (WebhookEvent, error) {
	return WebhookEvent{}, fmt.Errorf("%w: cash provider does not accept webhooks", domain.ErrInvalidInput)
}

func (c *CashAdapter) RefundPayment(_ context.Context, req RefundRequest) (RefundResult, error) {
	return RefundResult{
		ProviderRefundID: fmt.Sprintf("CASH-REF-%d-%d", req.PaymentID, time.Now().UTC().Unix()),
		Status:           "SUCCEEDED",
	}, nil
}
