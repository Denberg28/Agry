package api

import (
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Denberg28/Agry/internal/domain"
	"github.com/Denberg28/Agry/internal/interop"
)

// API — Per-IP Preorder Rate Limiter
// Prevents spam floods on public/guest drive-thru Wi-Fi without blocking normal shoppers.
// Allows up to 10 preorder submissions per IP per rolling 60-second window.
type ipRateLimiter struct {
	mu      sync.Mutex
	maxReq  int
	window  time.Duration
	buckets map[string][]time.Time
}

func newIPRateLimiter(maxReq int, window time.Duration) *ipRateLimiter {
	return &ipRateLimiter{
		maxReq:  maxReq,
		window:  window,
		buckets: make(map[string][]time.Time),
	}
}

func (l *ipRateLimiter) allow(ip string) bool {
	now := time.Now()
	cutoff := now.Add(-l.window)

	l.mu.Lock()
	defer l.mu.Unlock()

	// Periodic pruning keeps memory bounded on long-running Windows PCs.
	if len(l.buckets) > 1024 {
		for k, times := range l.buckets {
			if len(times) == 0 || times[len(times)-1].Before(cutoff) {
				delete(l.buckets, k)
			}
		}
	}

	recent := l.buckets[ip][:0]
	for _, ts := range l.buckets[ip] {
		if ts.After(cutoff) {
			recent = append(recent, ts)
		}
	}
	if len(recent) >= l.maxReq {
		l.buckets[ip] = recent
		return false
	}
	l.buckets[ip] = append(recent, now)
	return true
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		return strings.TrimSpace(r.RemoteAddr)
	}
	return host
}

// API — Customer Android Preorder Handlers (Least-Privilege Public Surface)
func (s *Server) handlePreorderCatalog(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.store.GetSettings(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	products, err := s.store.ListProducts(r.Context(), false)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	publicProducts := make([]map[string]any, 0, len(products))
	for _, p := range products {
		avail := p.AvailableStockMilli()
		publicProducts = append(publicProducts, map[string]any{
			"id":              p.ID,
			"sku":             p.SKU,
			"name":            p.Name,
			"category":        p.Category,
			"unit":            p.Unit,
			"price_cents":     p.PriceCents,
			"weighted":        p.Weighted,
			"stock_milli":     avail,
			"available_milli": avail,
			"low_stock_milli": p.LowStockMilli,
			"active":          p.Active,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"store_name":        cfg.StoreName,
		"store_address":     cfg.StoreAddress,
		"currency_code":     cfg.CurrencyCode,
		"currency_symbol":   cfg.CurrencySymbol,
		"tax_rate_bps":      cfg.TaxRateBps,
		"preorders_enabled": cfg.PreordersEnabled,
		"pickup_slots":      cfg.PickupSlots,
		"lanes":             cfg.Lanes,
		"products":          publicProducts,
	})
}

func (s *Server) handleCreatePreorder(w http.ResponseWriter, r *http.Request) {
	if !s.preorderLimiter.allow(clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "too many preorder attempts; please wait a moment and retry")
		return
	}
	var in domain.CreatePreorderInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid preorder JSON: "+err.Error())
		return
	}
	view, created, err := s.store.CreatePreorder(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if created {
		s.broker.Publish("preorder.created", view.ID)
		writeJSON(w, http.StatusCreated, view)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleTrackPreorder(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	token := strings.TrimSpace(r.Header.Get("X-Agry-Tracker-Token"))
	if token == "" {
		token = strings.TrimSpace(r.URL.Query().Get("token"))
	}
	view, err := s.store.GetPreorderByToken(r.Context(), id, token)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// API — Offline SVG QR Code & LAN URL Discovery for Android Customer Onboarding
func (s *Server) handlePreorderQR(w http.ResponseWriter, r *http.Request) {
	target := strings.TrimSpace(r.URL.Query().Get("url"))
	if target == "" {
		target = s.defaultPreorderURL(r)
	}
	if len(target) > 256 || (!strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://")) {
		writeError(w, http.StatusBadRequest, "url must start with http:// or https://")
		return
	}
	svg, err := interop.GenerateQRSVG(target)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "generate QR failed: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(svg))
}

func (s *Server) defaultPreorderURL(r *http.Request) string {
	_, port, err := net.SplitHostPort(s.cfg.ListenAddr)
	if err != nil || port == "" || port == "0" {
		if _, reqPort, pErr := net.SplitHostPort(r.Host); pErr == nil && reqPort != "" {
			port = reqPort
		} else {
			port = "8787"
		}
	}
	if ips := detectLANIPv4(); len(ips) > 0 && s.cfg.IsLANExposed() {
		return fmt.Sprintf("http://%s:%s/preorder", ips[0], port)
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return fmt.Sprintf("%s://%s/preorder", scheme, r.Host)
}

func detectLANIPv4() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() {
				continue
			}
			out = append(out, v4.String())
		}
	}
	return out
}
