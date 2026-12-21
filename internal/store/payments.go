package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Denberg28/Agry/internal/domain"
)

// Store — Payment Transactions, Idempotent Webhooks, Refunds & Daily Reconciliation
// Keeps Order status strictly separate from Payment status while guaranteeing ACID
// consistency across payment_transactions, payment_refunds, payment_webhook_events,
// and orders. Never stores raw card numbers, CVVs, or card auth secrets.

const paymentTxSelectBase = `
	SELECT pt.id, pt.order_id, COALESCE(o.queue_number, '') AS queue_number,
	       pt.business_date, pt.idempotency_key, pt.provider, pt.payment_method,
	       pt.status, pt.amount_cents, pt.refunded_cents, pt.currency,
	       pt.amount_tendered_cents, pt.change_cents,
	       pt.provider_session_id, pt.provider_payment_id, pt.provider_reference,
	       pt.checkout_url, pt.qr_payload, pt.failure_reason,
	       pt.expires_at, pt.paid_at, pt.created_by, pt.created_at, pt.updated_at
	FROM payment_transactions pt
	LEFT JOIN orders o ON o.id = pt.order_id
`

func scanPaymentTx(sc rowScanner) (domain.PaymentTransaction, error) {
	var p domain.PaymentTransaction
	var st string
	err := sc.Scan(
		&p.ID, &p.OrderID, &p.QueueNumber,
		&p.BusinessDate, &p.IdempotencyKey, &p.Provider, &p.PaymentMethod,
		&st, &p.AmountCents, &p.RefundedCents, &p.Currency,
		&p.AmountTenderedCents, &p.ChangeCents,
		&p.ProviderSessionID, &p.ProviderPaymentID, &p.ProviderReference,
		&p.CheckoutURL, &p.QRPayload, &p.FailureReason,
		&p.ExpiresAt, &p.PaidAt, &p.CreatedBy, &p.CreatedAt, &p.UpdatedAt,
	)
	p.Status = domain.PaymentTxStatus(st)
	return p, err
}

// insertDirectPaymentTx records an immediate offline CASH/manual payment ledger entry
// inside an existing CreateOrder or PayOrder transaction so daily reconciliation stays exact.
func insertDirectPaymentTx(
	ctx context.Context,
	tx *sql.Tx,
	orderID int64,
	bizDate, idempotencyKey, method, ref, currency string,
	amountCents, tenderedCents, changeCents int64,
	actor, now string,
) error {
	if strings.TrimSpace(currency) == "" {
		currency = "PHP"
	}
	if strings.TrimSpace(ref) == "" {
		ref = fmt.Sprintf("COUNTER-%d-%s", orderID, strings.ReplaceAll(now, ":", ""))
	}
	_, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO payment_transactions (
			order_id, business_date, idempotency_key, provider, payment_method, status,
			amount_cents, refunded_cents, currency, amount_tendered_cents, change_cents,
			provider_session_id, provider_payment_id, provider_reference,
			checkout_url, qr_payload, failure_reason, expires_at, paid_at,
			created_by, created_at, updated_at
		) VALUES (?, ?, ?, 'cash', ?, 'PAID', ?, 0, ?, ?, ?, ?, ?, ?, '', '', '', '', ?, ?, ?, ?);
	`,
		orderID, bizDate, idempotencyKey, method,
		amountCents, currency, tenderedCents, changeCents,
		ref, ref, ref, now,
		normalizeActor(actor, "pickup-window"), now, now,
	)
	return err
}

// PaymentSessionDraft carries provider-issued session details into SQLite atomically.
type PaymentSessionDraft struct {
	OrderID             int64
	ExpectedVersion     int64
	IdempotencyKey      string
	Provider            string
	PaymentMethod       string
	Status              domain.PaymentTxStatus
	AmountCents         int64
	Currency            string
	AmountTenderedCents int64
	ChangeCents         int64
	CompleteAfterPay    bool
	ProviderSessionID   string
	ProviderPaymentID   string
	ProviderReference   string
	CheckoutURL         string
	QRPayload           string
	ExpiresAt           string
	PaidAt              string
	Actor               string
}

// FindPaymentByIdempotencyKey looks up an existing transaction for safe retry deduplication.
func (s *Store) FindPaymentByIdempotencyKey(ctx context.Context, key string) (domain.PaymentTransaction, bool, error) {
	k := strings.TrimSpace(key)
	if k == "" {
		return domain.PaymentTransaction{}, false, nil
	}
	p, err := scanPaymentTx(s.db.QueryRowContext(ctx, paymentTxSelectBase+" WHERE pt.idempotency_key = ?;", k))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.PaymentTransaction{}, false, nil
	}
	if err != nil {
		return domain.PaymentTransaction{}, false, err
	}
	return p, true, nil
}

// SavePaymentSession persists a newly created provider payment session and updates order payment_status.
func (s *Store) SavePaymentSession(ctx context.Context, d PaymentSessionDraft) (domain.PaymentTransaction, domain.Order, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.PaymentTransaction{}, domain.Order{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

	if strings.TrimSpace(d.IdempotencyKey) != "" {
		existing, err := scanPaymentTx(tx.QueryRowContext(ctx, paymentTxSelectBase+" WHERE pt.idempotency_key = ?;", d.IdempotencyKey))
		if err == nil {
			_ = tx.Rollback()
			ord, oErr := s.GetOrder(ctx, existing.OrderID)
			return existing, ord, false, oErr
		} else if !errors.Is(err, sql.ErrNoRows) {
			return domain.PaymentTransaction{}, domain.Order{}, false, err
		}
	}

	ord, err := scanOrder(tx.QueryRowContext(ctx, orderSelectBase+" WHERE id = ?;", d.OrderID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.PaymentTransaction{}, domain.Order{}, false, domain.ErrNotFound
	}
	if err != nil {
		return domain.PaymentTransaction{}, domain.Order{}, false, err
	}
	if d.ExpectedVersion > 0 && ord.Version != d.ExpectedVersion {
		return domain.PaymentTransaction{}, domain.Order{}, false, domain.ErrConflict
	}
	if ord.Status == domain.StatusCancelled || ord.Status == domain.StatusVoided {
		return domain.PaymentTransaction{}, domain.Order{}, false, fmt.Errorf("%w: cannot pay a %s order", domain.ErrInvalidTransition, ord.Status)
	}
	if ord.PaymentStatus == domain.PaymentPaid {
		return domain.PaymentTransaction{}, domain.Order{}, false, domain.ErrPaymentAlreadyPaid
	}

	now := s.nowUTC()
	// Cancel any previously abandoned PENDING/AWAITING_PAYMENT sessions for this order so only one QR/session is active.
	if _, err := tx.ExecContext(ctx, `
		UPDATE payment_transactions
		SET status = 'CANCELLED', failure_reason = 'superseded by new payment session', updated_at = ?
		WHERE order_id = ? AND status IN ('PENDING', 'AWAITING_PAYMENT');
	`, now, ord.ID); err != nil {
		return domain.PaymentTransaction{}, domain.Order{}, false, err
	}

	currency := strings.ToUpper(strings.TrimSpace(d.Currency))
	if currency == "" {
		currency = "PHP"
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO payment_transactions (
			order_id, business_date, idempotency_key, provider, payment_method, status,
			amount_cents, refunded_cents, currency, amount_tendered_cents, change_cents,
			provider_session_id, provider_payment_id, provider_reference,
			checkout_url, qr_payload, failure_reason, expires_at, paid_at,
			created_by, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?, ?);
	`,
		ord.ID, ord.BusinessDate, d.IdempotencyKey, d.Provider, d.PaymentMethod, string(d.Status),
		d.AmountCents, currency, d.AmountTenderedCents, d.ChangeCents,
		d.ProviderSessionID, d.ProviderPaymentID, d.ProviderReference,
		d.CheckoutURL, d.QRPayload, d.ExpiresAt, d.PaidAt,
		normalizeActor(d.Actor, "cashier"), now, now,
	)
	if err != nil {
		return domain.PaymentTransaction{}, domain.Order{}, false, err
	}
	payID, _ := res.LastInsertId()

	nextOrderStatus := ord.Status
	completedAt := ord.CompletedAt
	nextPayStatus := domain.PaymentPending
	tendered := ord.AmountTenderedCents
	change := ord.ChangeCents
	if d.Status == domain.TxStatusPaid {
		nextPayStatus = domain.PaymentPaid
		tendered = d.AmountTenderedCents
		change = d.ChangeCents
		if d.CompleteAfterPay && (ord.Status == domain.StatusReady || ord.Status == domain.StatusQueued) {
			nextOrderStatus = domain.StatusCompleted
			completedAt = now
		}
	}

	updRes, err := tx.ExecContext(ctx, `
		UPDATE orders
		SET status = ?, payment_status = ?, payment_method = ?, payment_ref = ?,
		    amount_tendered_cents = ?, change_cents = ?, completed_at = ?,
		    version = version + 1, updated_at = ?
		WHERE id = ? AND version = ?;
	`,
		string(nextOrderStatus), string(nextPayStatus), d.PaymentMethod, trimMax(d.ProviderReference, 80),
		tendered, change, completedAt, now, ord.ID, ord.Version,
	)
	if err != nil {
		return domain.PaymentTransaction{}, domain.Order{}, false, err
	}
	if n, _ := updRes.RowsAffected(); n == 0 {
		return domain.PaymentTransaction{}, domain.Order{}, false, domain.ErrConflict
	}

	auditAction := "PAYMENT_SESSION_CREATED"
	if d.Status == domain.TxStatusPaid {
		auditAction = "ORDER_PAID"
	}
	detail := fmt.Sprintf("payment_id=%d provider=%s method=%s status=%s ref=%s amount_cents=%d",
		payID, d.Provider, d.PaymentMethod, d.Status, d.ProviderReference, d.AmountCents)
	if err := insertAuditTx(ctx, tx, ord.ID, auditAction, normalizeActor(d.Actor, "cashier"), detail, now); err != nil {
		return domain.PaymentTransaction{}, domain.Order{}, false, err
	}

	if err := tx.Commit(); err != nil {
		return domain.PaymentTransaction{}, domain.Order{}, false, err
	}
	savedPay, err := s.GetPaymentTransaction(ctx, payID)
	if err != nil {
		return domain.PaymentTransaction{}, domain.Order{}, true, err
	}
	savedOrd, err := s.GetOrder(ctx, ord.ID)
	return savedPay, savedOrd, true, err
}

// GetPaymentTransaction loads one payment transaction along with its refund history.
func (s *Store) GetPaymentTransaction(ctx context.Context, id int64) (domain.PaymentTransaction, error) {
	p, err := scanPaymentTx(s.db.QueryRowContext(ctx, paymentTxSelectBase+" WHERE pt.id = ?;", id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.PaymentTransaction{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.PaymentTransaction{}, err
	}
	refunds, err := s.listRefundsForPayment(ctx, p.ID)
	if err != nil {
		return domain.PaymentTransaction{}, err
	}
	p.Refunds = refunds
	return p, nil
}

// ListOrderPayments returns all payment attempts/sessions for one order, newest first.
func (s *Store) ListOrderPayments(ctx context.Context, orderID int64) ([]domain.PaymentTransaction, error) {
	rows, err := s.db.QueryContext(ctx, paymentTxSelectBase+" WHERE pt.order_id = ? ORDER BY pt.id DESC;", orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.PaymentTransaction, 0, 4)
	for rows.Next() {
		p, err := scanPaymentTx(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		refs, err := s.listRefundsForPayment(ctx, out[i].ID)
		if err != nil {
			return nil, err
		}
		out[i].Refunds = refs
	}
	return out, nil
}

func (s *Store) listRefundsForPayment(ctx context.Context, paymentID int64) ([]domain.PaymentRefund, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, payment_id, order_id, idempotency_key, provider, provider_refund_id,
		       amount_cents, reason, status, actor, created_at, updated_at
		FROM payment_refunds WHERE payment_id = ? ORDER BY id DESC;
	`, paymentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.PaymentRefund, 0, 2)
	for rows.Next() {
		var r domain.PaymentRefund
		if err := rows.Scan(
			&r.ID, &r.PaymentID, &r.OrderID, &r.IdempotencyKey, &r.Provider, &r.ProviderRefundID,
			&r.AmountCents, &r.Reason, &r.Status, &r.Actor, &r.CreatedAt, &r.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ApplyPaymentOutcome atomically applies a server-side verified status (PAID, FAILED, EXPIRED, CANCELLED)
// to both payment_transactions and orders inside a single SQLite transaction.
func (s *Store) ApplyPaymentOutcome(
	ctx context.Context,
	paymentID int64,
	targetStatus domain.PaymentTxStatus,
	providerPaymentID, providerRef, failureReason, paidAt, actor string,
	completeAfterPay bool,
) (domain.PaymentTransaction, domain.Order, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.PaymentTransaction{}, domain.Order{}, err
	}
	defer func() { _ = tx.Rollback() }()

	p, ord, err := s.applyPaymentOutcomeTx(ctx, tx, paymentID, targetStatus, providerPaymentID, providerRef, failureReason, paidAt, actor, completeAfterPay)
	if err != nil {
		return domain.PaymentTransaction{}, domain.Order{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.PaymentTransaction{}, domain.Order{}, err
	}
	savedPay, err := s.GetPaymentTransaction(ctx, p.ID)
	if err != nil {
		return p, ord, err
	}
	savedOrd, err := s.GetOrder(ctx, ord.ID)
	return savedPay, savedOrd, err
}

func (s *Store) applyPaymentOutcomeTx(
	ctx context.Context,
	tx *sql.Tx,
	paymentID int64,
	targetStatus domain.PaymentTxStatus,
	providerPaymentID, providerRef, failureReason, paidAt, actor string,
	completeAfterPay bool,
) (domain.PaymentTransaction, domain.Order, error) {
	p, err := scanPaymentTx(tx.QueryRowContext(ctx, paymentTxSelectBase+" WHERE pt.id = ?;", paymentID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.PaymentTransaction{}, domain.Order{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.PaymentTransaction{}, domain.Order{}, err
	}
	ord, err := scanOrder(tx.QueryRowContext(ctx, orderSelectBase+" WHERE id = ?;", p.OrderID))
	if err != nil {
		return domain.PaymentTransaction{}, domain.Order{}, err
	}

	// Never regress a PAID/REFUNDED transaction back to FAILED/EXPIRED/CANCELLED.
	if p.Status == domain.TxStatusPaid || p.Status == domain.TxStatusRefunded || p.Status == domain.TxStatusPartiallyRefunded {
		if targetStatus != domain.TxStatusPaid {
			return p, ord, nil
		}
	}

	now := s.nowUTC()
	if strings.TrimSpace(providerPaymentID) == "" {
		providerPaymentID = p.ProviderPaymentID
	}
	if strings.TrimSpace(providerRef) == "" {
		providerRef = p.ProviderReference
	}
	if targetStatus == domain.TxStatusPaid && strings.TrimSpace(paidAt) == "" {
		paidAt = now
	}
	if strings.TrimSpace(paidAt) == "" {
		paidAt = p.PaidAt
	}

	nextTendered := p.AmountTenderedCents
	if targetStatus == domain.TxStatusPaid && nextTendered == 0 {
		nextTendered = p.AmountCents
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE payment_transactions
		SET status = ?, provider_payment_id = ?, provider_reference = ?,
		    amount_tendered_cents = ?, failure_reason = ?, paid_at = ?, updated_at = ?
		WHERE id = ?;
	`, string(targetStatus), providerPaymentID, providerRef, nextTendered, trimMax(failureReason, 240), paidAt, now, p.ID); err != nil {
		return domain.PaymentTransaction{}, domain.Order{}, err
	}

	if targetStatus == domain.TxStatusPaid {
		nextOrderStatus := ord.Status
		completedAt := ord.CompletedAt
		if completeAfterPay && (ord.Status == domain.StatusReady || ord.Status == domain.StatusQueued) {
			nextOrderStatus = domain.StatusCompleted
			completedAt = now
		}
		change := int64(0)
		if nextTendered > ord.TotalCents {
			change = nextTendered - ord.TotalCents
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE orders
			SET status = ?, payment_status = 'PAID', payment_method = ?, payment_ref = ?,
			    amount_tendered_cents = ?, change_cents = ?, completed_at = ?,
			    version = version + 1, updated_at = ?
			WHERE id = ?;
		`, string(nextOrderStatus), p.PaymentMethod, trimMax(providerRef, 80), nextTendered, change, completedAt, now, ord.ID); err != nil {
			return domain.PaymentTransaction{}, domain.Order{}, err
		}
		detail := fmt.Sprintf("payment_id=%d provider=%s method=%s ref=%s verified_paid=true", p.ID, p.Provider, p.PaymentMethod, providerRef)
		if err := insertAuditTx(ctx, tx, ord.ID, "ORDER_PAID", normalizeActor(actor, "payment-gateway"), detail, now); err != nil {
			return domain.PaymentTransaction{}, domain.Order{}, err
		}
	} else if targetStatus == domain.TxStatusFailed || targetStatus == domain.TxStatusExpired || targetStatus == domain.TxStatusCancelled {
		// Unlock order back to UNPAID if not already paid so cashier can retry or take offline Cash.
		if ord.PaymentStatus != domain.PaymentPaid && ord.PaymentStatus != domain.PaymentVoided {
			if _, err := tx.ExecContext(ctx, `
				UPDATE orders
				SET payment_status = 'UNPAID', version = version + 1, updated_at = ?
				WHERE id = ?;
			`, now, ord.ID); err != nil {
				return domain.PaymentTransaction{}, domain.Order{}, err
			}
		}
		detail := fmt.Sprintf("payment_id=%d provider=%s status=%s reason=%s", p.ID, p.Provider, targetStatus, trimMax(failureReason, 160))
		if err := insertAuditTx(ctx, tx, ord.ID, "PAYMENT_"+string(targetStatus), normalizeActor(actor, "payment-gateway"), detail, now); err != nil {
			return domain.PaymentTransaction{}, domain.Order{}, err
		}
	}

	p.Status = targetStatus
	p.ProviderPaymentID = providerPaymentID
	p.ProviderReference = providerRef
	return p, ord, nil
}

// CancelPendingPayment cancels an active online session and unlocks the order back to UNPAID.
func (s *Store) CancelPendingPayment(ctx context.Context, paymentID int64, reason, actor string) (domain.PaymentTransaction, domain.Order, error) {
	p, err := s.GetPaymentTransaction(ctx, paymentID)
	if err != nil {
		return domain.PaymentTransaction{}, domain.Order{}, err
	}
	if p.Status == domain.TxStatusPaid || p.Status == domain.TxStatusRefunded || p.Status == domain.TxStatusPartiallyRefunded {
		return domain.PaymentTransaction{}, domain.Order{}, fmt.Errorf("%w: paid transactions must be refunded, not cancelled", domain.ErrInvalidTransition)
	}
	if strings.TrimSpace(reason) == "" {
		reason = "cancelled by cashier"
	}
	return s.ApplyPaymentOutcome(ctx, paymentID, domain.TxStatusCancelled, "", "", reason, "", actor, false)
}

// RecordAndApplyWebhookEvent provides atomic, idempotent webhook processing.
// Duplicate (provider, provider_event_id) deliveries are safely acknowledged with duplicate=true.
func (s *Store) RecordAndApplyWebhookEvent(
	ctx context.Context,
	provider, eventID, eventType, payloadSHA256 string,
	providerSessionID, providerPaymentID, providerRef string,
	targetStatus domain.PaymentTxStatus,
	failureReason, paidAt string,
) (ev domain.PaymentWebhookEvent, duplicate bool, updatedOrderID int64, err error) {
	now := s.nowUTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.PaymentWebhookEvent{}, false, 0, err
	}
	defer func() { _ = tx.Rollback() }()

	// Idempotent deduplication check on (provider, provider_event_id).
	var existingID int64
	var existingStatus string
	var existingPayID, existingOrdID int64
	err = tx.QueryRowContext(ctx, `
		SELECT id, processed_status, payment_id, order_id
		FROM payment_webhook_events
		WHERE provider = ? AND provider_event_id = ?;
	`, provider, eventID).Scan(&existingID, &existingStatus, &existingPayID, &existingOrdID)
	if err == nil {
		return domain.PaymentWebhookEvent{
			ID:              existingID,
			Provider:        provider,
			ProviderEventID: eventID,
			EventType:       eventType,
			SignatureValid:  true,
			PaymentID:       existingPayID,
			OrderID:         existingOrdID,
			PayloadSHA256:   payloadSHA256,
			ProcessedStatus: "DUPLICATE",
			Detail:          "duplicate webhook ignored idempotently",
			ReceivedAt:      now,
			ProcessedAt:     now,
		}, true, 0, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return domain.PaymentWebhookEvent{}, false, 0, err
	}

	// Match payment transaction by provider_session_id or provider_reference.
	var matchedPay domain.PaymentTransaction
	var matchErr error
	if strings.TrimSpace(providerSessionID) != "" {
		matchedPay, matchErr = scanPaymentTx(tx.QueryRowContext(ctx,
			paymentTxSelectBase+" WHERE pt.provider = ? AND pt.provider_session_id = ? ORDER BY pt.id DESC LIMIT 1;",
			provider, providerSessionID,
		))
	} else {
		matchErr = sql.ErrNoRows
	}
	if errors.Is(matchErr, sql.ErrNoRows) && strings.TrimSpace(providerRef) != "" {
		matchedPay, matchErr = scanPaymentTx(tx.QueryRowContext(ctx,
			paymentTxSelectBase+" WHERE pt.provider = ? AND pt.provider_reference = ? ORDER BY pt.id DESC LIMIT 1;",
			provider, providerRef,
		))
	}

	procStatus := "PROCESSED"
	detail := fmt.Sprintf("applied status=%s", targetStatus)
	var payID, ordID int64

	if errors.Is(matchErr, sql.ErrNoRows) {
		procStatus = "IGNORED"
		detail = "no matching local payment transaction for session/reference"
	} else if matchErr != nil {
		return domain.PaymentWebhookEvent{}, false, 0, matchErr
	} else {
		payID = matchedPay.ID
		ordID = matchedPay.OrderID
		if targetStatus == domain.TxStatusPaid || targetStatus == domain.TxStatusFailed ||
			targetStatus == domain.TxStatusExpired || targetStatus == domain.TxStatusCancelled {
			if _, _, err := s.applyPaymentOutcomeTx(ctx, tx, matchedPay.ID, targetStatus, providerPaymentID, providerRef, failureReason, paidAt, "webhook:"+provider, false); err != nil {
				return domain.PaymentWebhookEvent{}, false, 0, err
			}
			updatedOrderID = ordID
		} else {
			procStatus = "IGNORED"
			detail = "non-terminal webhook event recorded"
		}
	}

	res, err := tx.ExecContext(ctx, `
		INSERT INTO payment_webhook_events (
			provider, provider_event_id, event_type, signature_valid,
			payment_id, order_id, payload_sha256, processed_status, detail, received_at, processed_at
		) VALUES (?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?);
	`, provider, eventID, eventType, payID, ordID, payloadSHA256, procStatus, detail, now, now)
	if err != nil {
		if isUniqueViolation(err) {
			return domain.PaymentWebhookEvent{
				Provider:        provider,
				ProviderEventID: eventID,
				ProcessedStatus: "DUPLICATE",
			}, true, 0, nil
		}
		return domain.PaymentWebhookEvent{}, false, 0, err
	}
	whID, _ := res.LastInsertId()

	if err := tx.Commit(); err != nil {
		return domain.PaymentWebhookEvent{}, false, 0, err
	}
	return domain.PaymentWebhookEvent{
		ID:              whID,
		Provider:        provider,
		ProviderEventID: eventID,
		EventType:       eventType,
		SignatureValid:  true,
		PaymentID:       payID,
		OrderID:         ordID,
		PayloadSHA256:   payloadSHA256,
		ProcessedStatus: procStatus,
		Detail:          detail,
		ReceivedAt:      now,
		ProcessedAt:     now,
	}, false, updatedOrderID, nil
}

// RecordPaymentRefund atomically persists a full or partial refund and updates payment & order statuses.
func (s *Store) RecordPaymentRefund(
	ctx context.Context,
	paymentID int64,
	idempotencyKey, providerRefundID string,
	amountCents int64,
	reason, status, actor string,
) (domain.PaymentRefund, domain.PaymentTransaction, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.PaymentRefund{}, domain.PaymentTransaction{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

	if strings.TrimSpace(idempotencyKey) != "" {
		var existing domain.PaymentRefund
		err := tx.QueryRowContext(ctx, `
			SELECT id, payment_id, order_id, idempotency_key, provider, provider_refund_id,
			       amount_cents, reason, status, actor, created_at, updated_at
			FROM payment_refunds WHERE idempotency_key = ?;
		`, idempotencyKey).Scan(
			&existing.ID, &existing.PaymentID, &existing.OrderID, &existing.IdempotencyKey,
			&existing.Provider, &existing.ProviderRefundID, &existing.AmountCents,
			&existing.Reason, &existing.Status, &existing.Actor, &existing.CreatedAt, &existing.UpdatedAt,
		)
		if err == nil {
			_ = tx.Rollback()
			pay, pErr := s.GetPaymentTransaction(ctx, existing.PaymentID)
			return existing, pay, false, pErr
		} else if !errors.Is(err, sql.ErrNoRows) {
			return domain.PaymentRefund{}, domain.PaymentTransaction{}, false, err
		}
	}

	p, err := scanPaymentTx(tx.QueryRowContext(ctx, paymentTxSelectBase+" WHERE pt.id = ?;", paymentID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.PaymentRefund{}, domain.PaymentTransaction{}, false, domain.ErrNotFound
	}
	if err != nil {
		return domain.PaymentRefund{}, domain.PaymentTransaction{}, false, err
	}
	if p.Status != domain.TxStatusPaid && p.Status != domain.TxStatusPartiallyRefunded {
		return domain.PaymentRefund{}, domain.PaymentTransaction{}, false, fmt.Errorf("%w: only PAID transactions can be refunded (got %s)", domain.ErrInvalidTransition, p.Status)
	}
	remaining := p.AmountCents - p.RefundedCents
	if amountCents <= 0 || amountCents > remaining {
		return domain.PaymentRefund{}, domain.PaymentTransaction{}, false, fmt.Errorf("%w: requested %d cents exceeds remaining %d cents", domain.ErrRefundExceedsPaid, amountCents, remaining)
	}

	now := s.nowUTC()
	res, err := tx.ExecContext(ctx, `
		INSERT INTO payment_refunds (
			payment_id, order_id, idempotency_key, provider, provider_refund_id,
			amount_cents, reason, status, actor, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);
	`, p.ID, p.OrderID, idempotencyKey, p.Provider, providerRefundID, amountCents, trimMax(reason, 240), status, normalizeActor(actor, "manager"), now, now)
	if err != nil {
		return domain.PaymentRefund{}, domain.PaymentTransaction{}, false, err
	}
	refID, _ := res.LastInsertId()

	newRefunded := p.RefundedCents + amountCents
	nextTxStatus := domain.TxStatusPartiallyRefunded
	nextOrdPayStatus := domain.PaymentPartiallyRefunded
	if newRefunded >= p.AmountCents {
		nextTxStatus = domain.TxStatusRefunded
		nextOrdPayStatus = domain.PaymentRefunded
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE payment_transactions
		SET refunded_cents = ?, status = ?, updated_at = ?
		WHERE id = ?;
	`, newRefunded, string(nextTxStatus), now, p.ID); err != nil {
		return domain.PaymentRefund{}, domain.PaymentTransaction{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE orders
		SET payment_status = ?, version = version + 1, updated_at = ?
		WHERE id = ?;
	`, string(nextOrdPayStatus), now, p.OrderID); err != nil {
		return domain.PaymentRefund{}, domain.PaymentTransaction{}, false, err
	}

	detail := fmt.Sprintf("refund_id=%d payment_id=%d amount_cents=%d provider_ref=%s reason=%s",
		refID, p.ID, amountCents, providerRefundID, trimMax(reason, 160))
	if err := insertAuditTx(ctx, tx, p.OrderID, "PAYMENT_REFUNDED", normalizeActor(actor, "manager"), detail, now); err != nil {
		return domain.PaymentRefund{}, domain.PaymentTransaction{}, false, err
	}

	if err := tx.Commit(); err != nil {
		return domain.PaymentRefund{}, domain.PaymentTransaction{}, false, err
	}
	savedPay, err := s.GetPaymentTransaction(ctx, p.ID)
	if err != nil {
		return domain.PaymentRefund{}, domain.PaymentTransaction{}, true, err
	}
	savedRef := domain.PaymentRefund{
		ID:               refID,
		PaymentID:        p.ID,
		OrderID:          p.OrderID,
		IdempotencyKey:   idempotencyKey,
		Provider:         p.Provider,
		ProviderRefundID: providerRefundID,
		AmountCents:      amountCents,
		Reason:           trimMax(reason, 240),
		Status:           status,
		Actor:            normalizeActor(actor, "manager"),
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	return savedRef, savedPay, true, nil
}

// ExpireStalePayments marks overdue PENDING/AWAITING_PAYMENT transactions as EXPIRED
// and unlocks their orders back to UNPAID so abandoned QR attempts never block checkout.
func (s *Store) ExpireStalePayments(ctx context.Context) (int, error) {
	now := s.nowUTC()
	rows, err := s.db.QueryContext(ctx, `
		SELECT id FROM payment_transactions
		WHERE status IN ('PENDING', 'AWAITING_PAYMENT') AND expires_at != '' AND expires_at <= ?;
	`, now)
	if err != nil {
		return 0, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()

	expired := 0
	for _, id := range ids {
		if _, _, err := s.ApplyPaymentOutcome(ctx, id, domain.TxStatusExpired, "", "", "payment session timed out", "", "system-expiry", false); err == nil {
			expired++
		}
	}
	return expired, nil
}

// PaymentReconciliationReport summarizes daily payment settlement in Philippine time (UTC+8).
func (s *Store) PaymentReconciliationReport(ctx context.Context, businessDate string) (domain.PaymentReconciliationReport, error) {
	if strings.TrimSpace(businessDate) == "" {
		businessDate = s.businessDate()
	}
	// Auto-expire any stale pending online sessions before reporting.
	_, _ = s.ExpireStalePayments(ctx)

	rows, err := s.db.QueryContext(ctx, paymentTxSelectBase+" WHERE pt.business_date = ? ORDER BY pt.id DESC;", businessDate)
	if err != nil {
		return domain.PaymentReconciliationReport{}, err
	}
	defer rows.Close()

	rep := domain.PaymentReconciliationReport{
		BusinessDate: businessDate,
		Transactions: make([]domain.PaymentTransaction, 0, 32),
	}
	grouped := make(map[string]*domain.ProviderReconciliationRow)

	for rows.Next() {
		p, err := scanPaymentTx(rows)
		if err != nil {
			return domain.PaymentReconciliationReport{}, err
		}
		rep.TotalTransactions++
		rep.Transactions = append(rep.Transactions, p)

		key := p.Provider + "|" + p.PaymentMethod
		g, ok := grouped[key]
		if !ok {
			g = &domain.ProviderReconciliationRow{
				Provider:      p.Provider,
				PaymentMethod: p.PaymentMethod,
			}
			grouped[key] = g
		}

		switch p.Status {
		case domain.TxStatusPaid, domain.TxStatusPartiallyRefunded, domain.TxStatusRefunded:
			rep.PaidTransactions++
			rep.GrossPaidCents += p.AmountCents
			rep.RefundedCents += p.RefundedCents
			g.PaidCount++
			g.GrossPaidCents += p.AmountCents
			g.RefundedCents += p.RefundedCents
		case domain.TxStatusPending, domain.TxStatusAwaitingPayment:
			rep.PendingTransactions++
			g.PendingCount++
		case domain.TxStatusFailed, domain.TxStatusCancelled:
			rep.FailedTransactions++
			g.FailedCount++
		case domain.TxStatusExpired:
			rep.ExpiredTransactions++
			g.ExpiredCount++
		}
	}
	if err := rows.Err(); err != nil {
		return domain.PaymentReconciliationReport{}, err
	}

	rep.NetSettledCents = rep.GrossPaidCents - rep.RefundedCents
	rep.ByProviderMethod = make([]domain.ProviderReconciliationRow, 0, len(grouped))
	for _, g := range grouped {
		g.NetSettledCents = g.GrossPaidCents - g.RefundedCents
		rep.ByProviderMethod = append(rep.ByProviderMethod, *g)
	}
	sort.Slice(rep.ByProviderMethod, func(i, j int) bool {
		if rep.ByProviderMethod[i].Provider != rep.ByProviderMethod[j].Provider {
			return rep.ByProviderMethod[i].Provider < rep.ByProviderMethod[j].Provider
		}
		return rep.ByProviderMethod[i].PaymentMethod < rep.ByProviderMethod[j].PaymentMethod
	})

	// Count any PAID orders on this business date that lack a matching PAID ledger row (reconciliation discrepancy detector).
	_ = s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM orders o
		WHERE o.business_date = ? AND o.payment_status = 'PAID' AND o.status != 'VOIDED'
		  AND NOT EXISTS (
		      SELECT 1 FROM payment_transactions pt
		      WHERE pt.order_id = o.id AND pt.status IN ('PAID', 'PARTIALLY_REFUNDED', 'REFUNDED')
		  );
	`, businessDate).Scan(&rep.UnmatchedOrders)

	return rep, nil
}

// ListWebhookEvents returns recent webhook audit rows for operator/security diagnostics.
func (s *Store) ListWebhookEvents(ctx context.Context, limit int) ([]domain.PaymentWebhookEvent, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, provider, provider_event_id, event_type, signature_valid,
		       payment_id, order_id, payload_sha256, processed_status, detail, received_at, processed_at
		FROM payment_webhook_events ORDER BY id DESC LIMIT ?;
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.PaymentWebhookEvent, 0, limit)
	for rows.Next() {
		var ev domain.PaymentWebhookEvent
		var sig int
		if err := rows.Scan(
			&ev.ID, &ev.Provider, &ev.ProviderEventID, &ev.EventType, &sig,
			&ev.PaymentID, &ev.OrderID, &ev.PayloadSHA256, &ev.ProcessedStatus, &ev.Detail, &ev.ReceivedAt, &ev.ProcessedAt,
		); err != nil {
			return nil, err
		}
		ev.SignatureValid = sig != 0
		out = append(out, ev)
	}
	return out, rows.Err()
}

// Keep unused time import guarded cleanly if needed.
var _ = time.RFC3339
