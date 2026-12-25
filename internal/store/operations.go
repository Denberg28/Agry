package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/Denberg28/Agry/internal/domain"
)

// Store — Drive-through operational mutations (Phase 3)
// Packing assignment, lane/vehicle reassignment, mandatory-reason order recall,
// customer pickup verification, and abandoned/exception handling — all ACID & optimistic-locked.

// AssignOrder assigns/clears a packer and/or reassigns the drive-through lane or vehicle tag.
func (s *Store) AssignOrder(ctx context.Context, orderID int64, in domain.AssignOrderInput) (domain.Order, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Order{}, err
	}
	defer func() { _ = tx.Rollback() }()

	ord, err := scanOrder(tx.QueryRowContext(ctx, orderSelectBase+" WHERE id = ?;", orderID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Order{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Order{}, err
	}
	if in.ExpectedVersion > 0 && ord.Version != in.ExpectedVersion {
		return domain.Order{}, domain.ErrConflict
	}
	if !domain.IsActiveStatus(ord.Status) && ord.Status != domain.StatusPreorder {
		return domain.Order{}, fmt.Errorf("%w: cannot assign a %s order", domain.ErrInvalidTransition, ord.Status)
	}

	now := s.nowUTC()
	nextPacker := ord.AssignedPacker
	nextAssignedAt := ord.AssignedAt
	nextLane := ord.Lane
	nextVehicle := ord.VehicleTag
	var changes []string

	if in.ClearPacker {
		if nextPacker != "" {
			changes = append(changes, fmt.Sprintf("packer=%s->unassigned", nextPacker))
		}
		nextPacker = ""
		nextAssignedAt = ""
	} else if p := trimMax(in.AssignedPacker, 48); p != "" && p != nextPacker {
		changes = append(changes, fmt.Sprintf("packer=%s->%s", emptyDash(nextPacker), p))
		nextPacker = p
		nextAssignedAt = now
	}

	if l := trimMax(in.Lane, 48); l != "" && l != nextLane {
		changes = append(changes, fmt.Sprintf("lane=%s->%s", nextLane, l))
		nextLane = l
	}

	if v := trimMax(in.VehicleTag, domain.MaxVehicleTagLen); v != "" && v != nextVehicle {
		changes = append(changes, fmt.Sprintf("vehicle=%s->%s", emptyDash(nextVehicle), v))
		nextVehicle = v
	}

	if len(changes) == 0 {
		_ = tx.Rollback()
		return s.GetOrder(ctx, ord.ID)
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE orders
		SET assigned_packer = ?, assigned_at = ?, lane = ?, vehicle_tag = ?,
		    version = version + 1, updated_at = ?
		WHERE id = ? AND version = ?;
	`, nextPacker, nextAssignedAt, nextLane, nextVehicle, now, ord.ID, ord.Version)
	if err != nil {
		return domain.Order{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.Order{}, domain.ErrConflict
	}

	if err := insertAuditTx(ctx, tx, ord.ID, "ORDER_ASSIGNED", normalizeActor(in.Actor, "station"), strings.Join(changes, " "), now); err != nil {
		return domain.Order{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.Order{}, err
	}
	return s.GetOrder(ctx, ord.ID)
}

// RecallOrder returns a READY or PACKING order to PACKING/QUEUED with a mandatory reason
// and optional lane/packer reassignment.
func (s *Store) RecallOrder(ctx context.Context, orderID int64, in domain.RecallOrderInput) (domain.Order, error) {
	reason := trimMax(in.Reason, domain.MaxVoidReasonLen)
	if reason == "" {
		return domain.Order{}, fmt.Errorf("%w: recall reason is required", domain.ErrInvalidInput)
	}
	target := in.TargetStatus
	if target == "" {
		target = domain.StatusPacking
	}
	if target != domain.StatusPacking && target != domain.StatusQueued {
		return domain.Order{}, fmt.Errorf("%w: recall target must be PACKING or QUEUED", domain.ErrInvalidInput)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Order{}, err
	}
	defer func() { _ = tx.Rollback() }()

	ord, err := scanOrder(tx.QueryRowContext(ctx, orderSelectBase+" WHERE id = ?;", orderID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Order{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Order{}, err
	}
	if in.ExpectedVersion > 0 && ord.Version != in.ExpectedVersion {
		return domain.Order{}, domain.ErrConflict
	}
	if !domain.CanTransition(ord.Status, target) {
		return domain.Order{}, fmt.Errorf("%w: cannot recall order from %s to %s", domain.ErrInvalidTransition, ord.Status, target)
	}

	now := s.nowUTC()
	nextLane := ord.Lane
	if l := trimMax(in.Lane, 48); l != "" {
		nextLane = l
	}
	nextPacker := ord.AssignedPacker
	nextAssignedAt := ord.AssignedAt
	if p := trimMax(in.AssignedPacker, 48); p != "" {
		nextPacker = p
		nextAssignedAt = now
	}
	readyAt := ord.ReadyAt
	if target == domain.StatusPacking || target == domain.StatusQueued {
		readyAt = ""
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE orders
		SET status = ?, lane = ?, assigned_packer = ?, assigned_at = ?, ready_at = ?,
		    version = version + 1, updated_at = ?
		WHERE id = ? AND version = ?;
	`, string(target), nextLane, nextPacker, nextAssignedAt, readyAt, now, ord.ID, ord.Version)
	if err != nil {
		return domain.Order{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.Order{}, domain.ErrConflict
	}

	detail := fmt.Sprintf("%s -> %s lane=%s packer=%s reason=%s", ord.Status, target, nextLane, emptyDash(nextPacker), reason)
	if err := insertAuditTx(ctx, tx, ord.ID, "ORDER_RECALLED", normalizeActor(in.Actor, "station"), detail, now); err != nil {
		return domain.Order{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.Order{}, err
	}
	return s.GetOrder(ctx, ord.ID)
}

// VerifyOrderPickup confirms customer identity at handoff (claim code, vehicle tag, or queue #)
// and optionally completes the order when already settled.
func (s *Store) VerifyOrderPickup(ctx context.Context, orderID int64, in domain.VerifyPickupInput) (domain.Order, error) {
	method := strings.ToUpper(strings.TrimSpace(in.Method))
	if method == "" {
		method = domain.VerifyMethodOrderNo
	}
	switch method {
	case domain.VerifyMethodClaimCode, domain.VerifyMethodVehicleTag, domain.VerifyMethodOrderNo, domain.VerifyMethodBarcode:
	default:
		return domain.Order{}, fmt.Errorf("%w: unsupported verification method %q", domain.ErrInvalidInput, in.Method)
	}
	code := strings.TrimSpace(in.Code)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Order{}, err
	}
	defer func() { _ = tx.Rollback() }()

	ord, err := scanOrder(tx.QueryRowContext(ctx, orderSelectBase+" WHERE id = ?;", orderID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Order{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Order{}, err
	}
	if in.ExpectedVersion > 0 && ord.Version != in.ExpectedVersion {
		return domain.Order{}, domain.ErrConflict
	}
	if !domain.IsActiveStatus(ord.Status) {
		return domain.Order{}, fmt.Errorf("%w: cannot verify pickup for %s order", domain.ErrInvalidTransition, ord.Status)
	}

	switch method {
	case domain.VerifyMethodClaimCode:
		if ord.ClaimCode == "" {
			return domain.Order{}, fmt.Errorf("%w: order %s has no claim code; verify by ORDER_NO or VEHICLE_TAG", domain.ErrPickupVerifyFailed, ord.QueueNumber)
		}
		if !strings.EqualFold(code, ord.ClaimCode) {
			return domain.Order{}, fmt.Errorf("%w: claim code does not match", domain.ErrPickupVerifyFailed)
		}
	case domain.VerifyMethodVehicleTag:
		if code == "" {
			return domain.Order{}, fmt.Errorf("%w: vehicle tag confirmation is required", domain.ErrInvalidInput)
		}
		if ord.VehicleTag != "" && !strings.Contains(strings.ToLower(ord.VehicleTag), strings.ToLower(code)) &&
			!strings.Contains(strings.ToLower(code), strings.ToLower(ord.VehicleTag)) {
			return domain.Order{}, fmt.Errorf("%w: vehicle tag does not match %q", domain.ErrPickupVerifyFailed, ord.VehicleTag)
		}
	case domain.VerifyMethodOrderNo:
		if code != "" && !strings.EqualFold(code, ord.QueueNumber) {
			return domain.Order{}, fmt.Errorf("%w: queue number does not match %s", domain.ErrPickupVerifyFailed, ord.QueueNumber)
		}
	case domain.VerifyMethodBarcode:
		if code == "" {
			return domain.Order{}, fmt.Errorf("%w: scanned receipt barcode is required", domain.ErrInvalidInput)
		}
		tpl := domain.DefaultReceiptTemplate()
		if cfg, cfgErr := s.GetSettings(ctx); cfgErr == nil && cfg.ReceiptTemplate != nil {
			tpl = cfg.ReceiptTemplate.Normalize()
		}
		expectedCtrl := domain.ComputeOrderControlCode(ord, tpl)
		expectedSI := domain.FormatSINumber(ord.ID, tpl)
		stripped := strings.ToUpper(strings.Trim(code, "* "))
		if !strings.EqualFold(stripped, expectedCtrl) && !strings.EqualFold(stripped, expectedSI) && !strings.EqualFold(stripped, ord.QueueNumber) {
			return domain.Order{}, fmt.Errorf("%w: receipt control barcode does not match order %s", domain.ErrPickupVerifyFailed, ord.QueueNumber)
		}
	}

	now := s.nowUTC()
	actor := normalizeActor(in.Actor, "pickup-window")
	nextStatus := ord.Status
	completedAt := ord.CompletedAt

	if in.CompleteOrder {
		if ord.PaymentStatus != domain.PaymentPaid {
			return domain.Order{}, domain.ErrUnpaidOrder
		}
		if ord.Status != domain.StatusReady && ord.Status != domain.StatusQueued {
			return domain.Order{}, fmt.Errorf("%w: order must be READY before completing handoff (currently %s)", domain.ErrInvalidTransition, ord.Status)
		}
		nextStatus = domain.StatusCompleted
		completedAt = now
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE orders
		SET status = ?, completed_at = ?,
		    pickup_verified_by = ?, pickup_verified_at = ?, pickup_verification_method = ?,
		    version = version + 1, updated_at = ?
		WHERE id = ? AND version = ?;
	`, string(nextStatus), completedAt, actor, now, method, now, ord.ID, ord.Version)
	if err != nil {
		return domain.Order{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.Order{}, domain.ErrConflict
	}

	detail := fmt.Sprintf("method=%s status=%s", method, nextStatus)
	if err := insertAuditTx(ctx, tx, ord.ID, "PICKUP_VERIFIED", actor, detail, now); err != nil {
		return domain.Order{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.Order{}, err
	}
	return s.GetOrder(ctx, ord.ID)
}

// AbandonOrder handles abandoned, no-show, or incomplete drive-through orders with
// mandatory reason and explicit stock restoration policy (intact vs. spoiled perishables).
func (s *Store) AbandonOrder(ctx context.Context, orderID int64, in domain.AbandonOrderInput) (domain.Order, error) {
	reason := trimMax(in.Reason, domain.MaxVoidReasonLen)
	if reason == "" {
		return domain.Order{}, fmt.Errorf("%w: reason is required to mark an order abandoned", domain.ErrInvalidInput)
	}
	excType := strings.ToUpper(strings.TrimSpace(in.ExceptionType))
	if excType == "" {
		excType = domain.ExceptionAbandoned
	}
	switch excType {
	case domain.ExceptionAbandoned, domain.ExceptionNoShow, domain.ExceptionIncomplete:
	default:
		return domain.Order{}, fmt.Errorf("%w: unsupported exception_type %q", domain.ErrInvalidInput, in.ExceptionType)
	}
	restoreStock := true
	if in.RestoreStock != nil {
		restoreStock = *in.RestoreStock
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Order{}, err
	}
	defer func() { _ = tx.Rollback() }()

	ord, err := scanOrder(tx.QueryRowContext(ctx, orderSelectBase+" WHERE id = ?;", orderID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Order{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Order{}, err
	}
	if in.ExpectedVersion > 0 && ord.Version != in.ExpectedVersion {
		return domain.Order{}, domain.ErrConflict
	}
	if !domain.CanTransition(ord.Status, domain.StatusAbandoned) {
		return domain.Order{}, fmt.Errorf("%w: cannot mark %s order abandoned", domain.ErrInvalidTransition, ord.Status)
	}

	now := s.nowUTC()
	if restoreStock {
		if err := restoreOrderStockTx(ctx, tx, ord.ID, now); err != nil {
			return domain.Order{}, err
		}
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE orders
		SET status = 'ABANDONED', exception_type = ?, void_reason = ?, abandoned_at = ?,
		    version = version + 1, updated_at = ?
		WHERE id = ? AND version = ?;
	`, excType, reason, now, now, ord.ID, ord.Version)
	if err != nil {
		return domain.Order{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.Order{}, domain.ErrConflict
	}

	detail := fmt.Sprintf("type=%s restore_stock=%v reason=%s", excType, restoreStock, reason)
	if err := insertAuditTx(ctx, tx, ord.ID, "ORDER_ABANDONED", normalizeActor(in.Actor, "supervisor"), detail, now); err != nil {
		return domain.Order{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.Order{}, err
	}
	return s.GetOrder(ctx, ord.ID)
}

// Store — Cashier Shift Management & Cash Drawer Reconciliation (Phase 3)

// OpenCashierShift opens a new drawer shift for a cashier with an exact opening float.
func (s *Store) OpenCashierShift(ctx context.Context, in domain.OpenShiftInput) (domain.CashierShift, error) {
	cashier := normalizeActor(in.CashierUsername, "")
	if cashier == "" {
		return domain.CashierShift{}, fmt.Errorf("%w: cashier_username is required", domain.ErrInvalidInput)
	}
	if in.OpeningFloatCents < 0 || in.OpeningFloatCents > domain.MaxPriceCents {
		return domain.CashierShift{}, fmt.Errorf("%w: opening_float_cents must be >= 0", domain.ErrInvalidInput)
	}
	station := trimMax(in.StationName, 64)
	if station == "" {
		station = "Window 1"
	}
	lane := trimMax(in.Lane, 48)
	if lane == "" {
		lane = "Lane 1"
	}
	notes := trimMax(in.OpeningNotes, domain.MaxNotesLen)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.CashierShift{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var existingID int64
	err = tx.QueryRowContext(ctx, `
		SELECT id FROM cashier_shifts WHERE cashier_username = ? AND status = 'OPEN' LIMIT 1;
	`, cashier).Scan(&existingID)
	if err == nil {
		return domain.CashierShift{}, domain.ErrShiftAlreadyOpen
	} else if !errors.Is(err, sql.ErrNoRows) {
		return domain.CashierShift{}, err
	}

	now := s.nowUTC()
	bizDate := s.businessDate()
	res, err := tx.ExecContext(ctx, `
		INSERT INTO cashier_shifts (
			business_date, station_name, lane, cashier_user_id, cashier_username, status,
			opening_float_cents, expected_cash_cents, opening_notes, opened_at
		) VALUES (?, ?, ?, ?, ?, 'OPEN', ?, ?, ?, ?);
	`, bizDate, station, lane, in.CashierUserID, cashier, in.OpeningFloatCents, in.OpeningFloatCents, notes, now)
	if err != nil {
		return domain.CashierShift{}, err
	}
	shiftID, err := res.LastInsertId()
	if err != nil {
		return domain.CashierShift{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.CashierShift{}, err
	}
	return s.GetCashierShift(ctx, shiftID)
}

// RecordCashDrawerMovement appends an audited PAID_IN, PAID_OUT, or CASH_DROP entry.
func (s *Store) RecordCashDrawerMovement(ctx context.Context, shiftID int64, in domain.CashDrawerMovementInput) (domain.CashierShift, error) {
	mType := strings.ToUpper(strings.TrimSpace(in.MovementType))
	switch mType {
	case domain.DrawerPaidIn, domain.DrawerPaidOut, domain.DrawerCashDrop:
	default:
		return domain.CashierShift{}, fmt.Errorf("%w: movement_type must be PAID_IN, PAID_OUT, or CASH_DROP", domain.ErrInvalidInput)
	}
	if in.AmountCents <= 0 || in.AmountCents > domain.MaxPriceCents {
		return domain.CashierShift{}, fmt.Errorf("%w: amount_cents must be > 0", domain.ErrInvalidInput)
	}
	reason := trimMax(in.Reason, domain.MaxVoidReasonLen)
	if reason == "" {
		return domain.CashierShift{}, fmt.Errorf("%w: movement reason is required", domain.ErrInvalidInput)
	}
	actor := normalizeActor(in.Actor, "cashier")

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.CashierShift{}, err
	}
	defer func() { _ = tx.Rollback() }()

	sh, err := scanCashierShift(tx.QueryRowContext(ctx, shiftSelectBase+" WHERE id = ?;", shiftID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.CashierShift{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.CashierShift{}, err
	}
	if sh.Status != domain.ShiftStatusOpen {
		return domain.CashierShift{}, domain.ErrShiftClosed
	}

	now := s.nowUTC()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO cash_drawer_movements (shift_id, movement_type, amount_cents, reason, actor, created_at)
		VALUES (?, ?, ?, ?, ?, ?);
	`, shiftID, mType, in.AmountCents, reason, actor, now); err != nil {
		return domain.CashierShift{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.CashierShift{}, err
	}
	return s.GetCashierShift(ctx, shiftID)
}

// CloseCashierShift freezes exact cash sales, refunds, drawer movements, expected cash,
// and physical cash count variance into an immutable closed shift record.
func (s *Store) CloseCashierShift(ctx context.Context, shiftID int64, in domain.CloseShiftInput) (domain.CashierShift, error) {
	if in.CountedCashCents < 0 || in.CountedCashCents > domain.MaxPriceCents {
		return domain.CashierShift{}, fmt.Errorf("%w: counted_cash_cents must be >= 0", domain.ErrInvalidInput)
	}
	notes := trimMax(in.ClosingNotes, domain.MaxNotesLen)
	closedBy := normalizeActor(in.ClosedBy, "cashier")

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.CashierShift{}, err
	}
	defer func() { _ = tx.Rollback() }()

	sh, err := scanCashierShift(tx.QueryRowContext(ctx, shiftSelectBase+" WHERE id = ?;", shiftID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.CashierShift{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.CashierShift{}, err
	}
	if sh.Status != domain.ShiftStatusOpen {
		return domain.CashierShift{}, domain.ErrShiftClosed
	}

	now := s.nowUTC()
	if err := s.hydrateShiftMetricsTx(ctx, tx, &sh, now); err != nil {
		return domain.CashierShift{}, err
	}
	variance := in.CountedCashCents - sh.ExpectedCashCents

	if _, err := tx.ExecContext(ctx, `
		UPDATE cashier_shifts
		SET status = 'CLOSED',
		    cash_sales_cents = ?, cash_refunds_cents = ?, non_cash_sales_cents = ?,
		    paid_in_cents = ?, paid_out_cents = ?, cash_drop_cents = ?,
		    expected_cash_cents = ?, counted_cash_cents = ?, variance_cents = ?,
		    order_count = ?, closing_notes = ?, closed_at = ?, closed_by = ?
		WHERE id = ? AND status = 'OPEN';
	`,
		sh.CashSalesCents, sh.CashRefundsCents, sh.NonCashSalesCents,
		sh.PaidInCents, sh.PaidOutCents, sh.CashDropCents,
		sh.ExpectedCashCents, in.CountedCashCents, variance,
		sh.OrderCount, notes, now, closedBy, sh.ID,
	); err != nil {
		return domain.CashierShift{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.CashierShift{}, err
	}
	return s.GetCashierShift(ctx, sh.ID)
}

// GetOpenShiftForCashier returns the currently open shift for username (or any open shift if username=="").
func (s *Store) GetOpenShiftForCashier(ctx context.Context, username string) (*domain.CashierShift, error) {
	var row *sql.Row
	if strings.TrimSpace(username) != "" {
		row = s.db.QueryRowContext(ctx, shiftSelectBase+" WHERE cashier_username = ? AND status = 'OPEN' ORDER BY id DESC LIMIT 1;", strings.TrimSpace(username))
	} else {
		row = s.db.QueryRowContext(ctx, shiftSelectBase+" WHERE status = 'OPEN' ORDER BY id DESC LIMIT 1;")
	}
	sh, err := scanCashierShift(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := s.hydrateShiftLive(ctx, &sh); err != nil {
		return nil, err
	}
	return &sh, nil
}

// GetCashierShift returns one shift with live drawer metrics (when OPEN) and movements.
func (s *Store) GetCashierShift(ctx context.Context, shiftID int64) (domain.CashierShift, error) {
	sh, err := scanCashierShift(s.db.QueryRowContext(ctx, shiftSelectBase+" WHERE id = ?;", shiftID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.CashierShift{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.CashierShift{}, err
	}
	if err := s.hydrateShiftLive(ctx, &sh); err != nil {
		return domain.CashierShift{}, err
	}
	return sh, nil
}

// ListCashierShifts lists cashier shifts filtered optionally by business date and status.
func (s *Store) ListCashierShifts(ctx context.Context, businessDate, status string, limit int) ([]domain.CashierShift, error) {
	var where []string
	var args []any
	if d := strings.TrimSpace(businessDate); d != "" {
		where = append(where, "business_date = ?")
		args = append(args, d)
	}
	if st := strings.ToUpper(strings.TrimSpace(status)); st != "" {
		where = append(where, "status = ?")
		args = append(args, st)
	}
	query := shiftSelectBase
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	query += fmt.Sprintf(" ORDER BY id DESC LIMIT %d;", limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	shifts := make([]domain.CashierShift, 0, 16)
	for rows.Next() {
		sh, err := scanCashierShift(rows)
		if err != nil {
			return nil, err
		}
		shifts = append(shifts, sh)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for i := range shifts {
		if err := s.hydrateShiftLive(ctx, &shifts[i]); err != nil {
			return nil, err
		}
	}
	return shifts, nil
}

func (s *Store) hydrateShiftLive(ctx context.Context, sh *domain.CashierShift) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if sh.Status == domain.ShiftStatusOpen {
		if err := s.hydrateShiftMetricsTx(ctx, tx, sh, s.nowUTC()); err != nil {
			return err
		}
	}
	movs, err := listShiftMovementsTx(ctx, tx, sh.ID)
	if err != nil {
		return err
	}
	sh.Movements = movs
	return nil
}

func (s *Store) hydrateShiftMetricsTx(ctx context.Context, tx *sql.Tx, sh *domain.CashierShift, endTime string) error {
	var cashSales, nonCashSales int64
	var orderCount int
	if err := tx.QueryRowContext(ctx, `
		SELECT
			COALESCE(SUM(CASE WHEN payment_method = 'CASH' THEN amount_cents ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN payment_method <> 'CASH' THEN amount_cents ELSE 0 END), 0),
			COUNT(DISTINCT order_id)
		FROM payment_transactions
		WHERE status IN ('PAID', 'PARTIALLY_REFUNDED', 'REFUNDED')
		  AND paid_at >= ? AND paid_at <= ?
		  AND (created_by = ? OR created_by IN ('order-window', 'pickup-window', 'cashier', 'station'));
	`, sh.OpenedAt, endTime, sh.CashierUsername).Scan(&cashSales, &nonCashSales, &orderCount); err != nil {
		return err
	}

	var cashRefunds int64
	if err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(r.amount_cents), 0)
		FROM payment_refunds r
		JOIN payment_transactions pt ON pt.id = r.payment_id
		WHERE r.status = 'SUCCEEDED'
		  AND pt.payment_method = 'CASH'
		  AND r.created_at >= ? AND r.created_at <= ?;
	`, sh.OpenedAt, endTime).Scan(&cashRefunds); err != nil {
		return err
	}

	var paidIn, paidOut, cashDrop int64
	if err := tx.QueryRowContext(ctx, `
		SELECT
			COALESCE(SUM(CASE WHEN movement_type = 'PAID_IN' THEN amount_cents ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN movement_type = 'PAID_OUT' THEN amount_cents ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN movement_type = 'CASH_DROP' THEN amount_cents ELSE 0 END), 0)
		FROM cash_drawer_movements
		WHERE shift_id = ?;
	`, sh.ID).Scan(&paidIn, &paidOut, &cashDrop); err != nil {
		return err
	}

	sh.CashSalesCents = cashSales
	sh.CashRefundsCents = cashRefunds
	sh.NonCashSalesCents = nonCashSales
	sh.PaidInCents = paidIn
	sh.PaidOutCents = paidOut
	sh.CashDropCents = cashDrop
	sh.OrderCount = orderCount
	sh.ExpectedCashCents = sh.OpeningFloatCents + cashSales - cashRefunds + paidIn - paidOut - cashDrop
	return nil
}

func listShiftMovementsTx(ctx context.Context, tx *sql.Tx, shiftID int64) ([]domain.CashDrawerMovement, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT id, shift_id, movement_type, amount_cents, reason, actor, created_at
		FROM cash_drawer_movements WHERE shift_id = ? ORDER BY id DESC;
	`, shiftID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]domain.CashDrawerMovement, 0, 8)
	for rows.Next() {
		var m domain.CashDrawerMovement
		if err := rows.Scan(&m.ID, &m.ShiftID, &m.MovementType, &m.AmountCents, &m.Reason, &m.Actor, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

const shiftSelectBase = `
	SELECT id, business_date, station_name, lane, cashier_user_id, cashier_username, status,
	       opening_float_cents, cash_sales_cents, cash_refunds_cents, non_cash_sales_cents,
	       paid_in_cents, paid_out_cents, cash_drop_cents,
	       expected_cash_cents, counted_cash_cents, variance_cents, order_count,
	       opening_notes, closing_notes, opened_at, closed_at, closed_by
	FROM cashier_shifts
`

func scanCashierShift(r rowScanner) (domain.CashierShift, error) {
	var sh domain.CashierShift
	err := r.Scan(
		&sh.ID, &sh.BusinessDate, &sh.StationName, &sh.Lane, &sh.CashierUserID, &sh.CashierUsername, &sh.Status,
		&sh.OpeningFloatCents, &sh.CashSalesCents, &sh.CashRefundsCents, &sh.NonCashSalesCents,
		&sh.PaidInCents, &sh.PaidOutCents, &sh.CashDropCents,
		&sh.ExpectedCashCents, &sh.CountedCashCents, &sh.VarianceCents, &sh.OrderCount,
		&sh.OpeningNotes, &sh.ClosingNotes, &sh.OpenedAt, &sh.ClosedAt, &sh.ClosedBy,
	)
	return sh, err
}

func emptyDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}
