package endpointstorage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"topsailai_agent_cluster/internal/protocol"
)

// ErrModelRevertNotFound identifies an absent pending-revert row.
var ErrModelRevertNotFound = errors.New("model revert not found")

// PendingModelRevert is one durable active or terminal restore row.
type PendingModelRevert struct {
	SessionResourceID  string
	AdapterID          string
	ProviderGeneration string
	ProviderTarget     string
	PreviousProfileID  string
	SelectedProfileID  string
	ExpiresAtMS        int64
	Status             string
	LastError          string
	CreatedAtMS        int64
	UpdatedAtMS        int64
}

// ModelRevertPreparation is the private recovery record armed before Provider invocation.
type ModelRevertPreparation struct {
	CommandID string
	Row       PendingModelRevert
}

// PutPendingModelRevert atomically installs the latest acknowledged temporary
// selection for one session. The session key is the active-slot bound.
func (s *Store) PutPendingModelRevert(ctx context.Context, row PendingModelRevert) error {
	if err := validatePendingModelRevert(row); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO model_pending_revert(session_resource_id, adapter_id, provider_generation, provider_target, previous_profile_id, selected_profile_id, expires_at_ms, status, last_error, created_at_ms, updated_at_ms) VALUES(?,?,?,?,?,?,?,?,NULL,?,?) ON CONFLICT(session_resource_id) DO UPDATE SET adapter_id=excluded.adapter_id, provider_generation=excluded.provider_generation, provider_target=excluded.provider_target, previous_profile_id=excluded.previous_profile_id, selected_profile_id=excluded.selected_profile_id, expires_at_ms=excluded.expires_at_ms, status=excluded.status, last_error=NULL, created_at_ms=excluded.created_at_ms, updated_at_ms=excluded.updated_at_ms`, row.SessionResourceID, row.AdapterID, row.ProviderGeneration, row.ProviderTarget, row.PreviousProfileID, row.SelectedProfileID, row.ExpiresAtMS, protocol.ModelRevertPending, row.CreatedAtMS, row.UpdatedAtMS)
	if err != nil {
		return fmt.Errorf("store pending model revert: %w", err)
	}
	return nil
}

// GetModelRevert returns one session's current pending or terminal row.
func (s *Store) GetModelRevert(ctx context.Context, sessionResourceID string) (PendingModelRevert, error) {
	if strings.TrimSpace(sessionResourceID) == "" {
		return PendingModelRevert{}, errors.New("session resource ID is required")
	}
	row, err := scanModelRevert(s.db.QueryRowContext(ctx, modelRevertSelect+` WHERE session_resource_id=?`, sessionResourceID))
	if errors.Is(err, sql.ErrNoRows) {
		return PendingModelRevert{}, fmt.Errorf("%w for session %q", ErrModelRevertNotFound, sessionResourceID)
	}
	return row, err
}

// ListDueModelReverts returns an expiry-ordered bounded batch for catch-up and
// periodic execution. A zero or negative limit is rejected rather than unbounded.
func (s *Store) ListDueModelReverts(ctx context.Context, nowMS int64, limit int) ([]PendingModelRevert, error) {
	if nowMS < 1 || limit < 1 {
		return nil, errors.New("timestamp and positive limit are required")
	}
	rows, err := s.db.QueryContext(ctx, modelRevertSelect+` WHERE status=? AND expires_at_ms<=? ORDER BY expires_at_ms ASC, session_resource_id ASC LIMIT ?`, protocol.ModelRevertPending, nowMS, limit)
	if err != nil {
		return nil, fmt.Errorf("list due model reverts: %w", err)
	}
	defer rows.Close()
	result := make([]PendingModelRevert, 0)
	for rows.Next() {
		row, err := scanModelRevert(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

// CompleteModelRevert changes exactly the still-pending row observed by the
// caller. Matching updated_at_ms prevents an old worker from completing a newer
// last-wins timer installed for the same session.
func (s *Store) CompleteModelRevert(ctx context.Context, sessionResourceID string, expectedUpdatedAtMS int64, status, lastError string, nowMS int64) (bool, error) {
	if status == protocol.ModelRevertPending {
		return false, errors.New("completion status must be terminal")
	}
	if err := protocol.ValidateModelRevertStatus(status); err != nil {
		return false, err
	}
	if sessionResourceID == "" || expectedUpdatedAtMS < 1 || nowMS < 1 {
		return false, errors.New("session resource ID and timestamps are required")
	}
	if len(lastError) > protocol.MaxModelRevertErrorBytes {
		lastError = lastError[:protocol.MaxModelRevertErrorBytes]
	}
	result, err := s.db.ExecContext(ctx, `UPDATE model_pending_revert SET status=?, last_error=?, updated_at_ms=? WHERE session_resource_id=? AND status=? AND updated_at_ms=?`, status, nullableModelError(lastError), nowMS, sessionResourceID, protocol.ModelRevertPending, expectedUpdatedAtMS)
	if err != nil {
		return false, fmt.Errorf("complete model revert: %w", err)
	}
	affected, err := result.RowsAffected()
	return affected == 1, err
}

// ExpireTerminalModelReverts removes only terminal evidence older than the
// retention cutoff. Pending timers are structurally excluded.
func (s *Store) ExpireTerminalModelReverts(ctx context.Context, cutoffMS int64, limit int) ([]protocol.ModelPendingRevert, error) {
	if cutoffMS < 1 || limit < 1 {
		return nil, errors.New("cutoff and positive limit are required")
	}
	rows, err := s.db.QueryContext(ctx, modelRevertSelect+` WHERE status<>? AND updated_at_ms<? ORDER BY updated_at_ms ASC, session_resource_id ASC LIMIT ?`, protocol.ModelRevertPending, cutoffMS, limit)
	if err != nil {
		return nil, fmt.Errorf("list expired model reverts: %w", err)
	}
	defer rows.Close()
	expired := make([]protocol.ModelPendingRevert, 0)
	ids := make([]string, 0)
	for rows.Next() {
		row, err := scanModelRevert(rows)
		if err != nil {
			return nil, err
		}
		expired = append(expired, row.Public())
		ids = append(ids, row.SessionResourceID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range ids {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM model_pending_revert WHERE session_resource_id=? AND status<>? AND updated_at_ms<?`, id, protocol.ModelRevertPending, cutoffMS); err != nil {
			return nil, fmt.Errorf("expire model revert %q: %w", id, err)
		}
	}
	return expired, nil
}

// Public removes Provider-local execution identity from the read projection.
func (r PendingModelRevert) Public() protocol.ModelPendingRevert {
	return protocol.ModelPendingRevert{SessionResourceID: r.SessionResourceID, PreviousProfileID: r.PreviousProfileID, SelectedProfileID: r.SelectedProfileID, ExpiresAtMS: r.ExpiresAtMS, Status: r.Status, LastError: r.LastError, UpdatedAtMS: r.UpdatedAtMS}
}

const modelRevertSelect = `SELECT session_resource_id, adapter_id, provider_generation, provider_target, previous_profile_id, selected_profile_id, expires_at_ms, status, COALESCE(last_error,''), created_at_ms, updated_at_ms FROM model_pending_revert`

type modelRevertScanner interface {
	Scan(...any) error
}

func scanModelRevert(scanner modelRevertScanner) (PendingModelRevert, error) {
	var row PendingModelRevert
	err := scanner.Scan(&row.SessionResourceID, &row.AdapterID, &row.ProviderGeneration, &row.ProviderTarget, &row.PreviousProfileID, &row.SelectedProfileID, &row.ExpiresAtMS, &row.Status, &row.LastError, &row.CreatedAtMS, &row.UpdatedAtMS)
	return row, err
}

func validatePendingModelRevert(row PendingModelRevert) error {
	if row.SessionResourceID == "" || row.AdapterID == "" || row.ProviderGeneration == "" || row.PreviousProfileID == "" || row.SelectedProfileID == "" {
		return errors.New("session, adapter, generation, previous profile and selected profile are required")
	}
	if len(row.PreviousProfileID) > protocol.MaxModelProfileIDBytes || len(row.SelectedProfileID) > protocol.MaxModelProfileIDBytes {
		return errors.New("model profile identifier exceeds its bound")
	}
	if row.ExpiresAtMS < 1 || row.CreatedAtMS < 1 || row.UpdatedAtMS < 1 {
		return errors.New("expiry and timestamps are required")
	}
	return nil
}

func nullableModelError(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// PrepareModelRevert durably records the recovery facts before Provider invocation.
// It does not replace the active timer for the session.
func (s *Store) PrepareModelRevert(ctx context.Context, commandID string, row PendingModelRevert) error {
	if commandID == "" {
		return errors.New("command ID is required")
	}
	if err := validatePendingModelRevert(row); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO model_revert_preparation(session_resource_id, command_id, adapter_id, provider_generation, provider_target, previous_profile_id, selected_profile_id, expires_at_ms, created_at_ms) VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(session_resource_id) DO UPDATE SET command_id=excluded.command_id, adapter_id=excluded.adapter_id, provider_generation=excluded.provider_generation, provider_target=excluded.provider_target, previous_profile_id=excluded.previous_profile_id, selected_profile_id=excluded.selected_profile_id, expires_at_ms=excluded.expires_at_ms, created_at_ms=excluded.created_at_ms`, row.SessionResourceID, commandID, row.AdapterID, row.ProviderGeneration, row.ProviderTarget, row.PreviousProfileID, row.SelectedProfileID, row.ExpiresAtMS, row.CreatedAtMS)
	if err != nil {
		return fmt.Errorf("prepare model revert: %w", err)
	}
	return nil
}

// ListModelRevertPreparations returns a bounded oldest-first recovery batch.
func (s *Store) ListModelRevertPreparations(ctx context.Context, limit int) ([]ModelRevertPreparation, error) {
	if limit < 1 {
		return nil, errors.New("positive limit is required")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT command_id, session_resource_id, adapter_id, provider_generation, provider_target, previous_profile_id, selected_profile_id, expires_at_ms, created_at_ms FROM model_revert_preparation ORDER BY created_at_ms ASC, command_id ASC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list model revert preparations: %w", err)
	}
	defer rows.Close()
	result := make([]ModelRevertPreparation, 0)
	for rows.Next() {
		var item ModelRevertPreparation
		if err := rows.Scan(&item.CommandID, &item.Row.SessionResourceID, &item.Row.AdapterID, &item.Row.ProviderGeneration, &item.Row.ProviderTarget, &item.Row.PreviousProfileID, &item.Row.SelectedProfileID, &item.Row.ExpiresAtMS, &item.Row.CreatedAtMS); err != nil {
			return nil, err
		}
		item.Row.Status = protocol.ModelRevertPending
		item.Row.UpdatedAtMS = item.Row.CreatedAtMS
		result = append(result, item)
	}
	return result, rows.Err()
}

// PromotePreparedModelRevert atomically makes one proven preparation active.
func (s *Store) PromotePreparedModelRevert(ctx context.Context, commandID string, nowMS int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin model revert promotion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	result, err := tx.ExecContext(ctx, `INSERT INTO model_pending_revert(session_resource_id, adapter_id, provider_generation, provider_target, previous_profile_id, selected_profile_id, expires_at_ms, status, last_error, created_at_ms, updated_at_ms) SELECT session_resource_id, adapter_id, provider_generation, provider_target, previous_profile_id, selected_profile_id, expires_at_ms, ?, NULL, created_at_ms, ? FROM model_revert_preparation WHERE command_id=? ON CONFLICT(session_resource_id) DO UPDATE SET adapter_id=excluded.adapter_id, provider_generation=excluded.provider_generation, provider_target=excluded.provider_target, previous_profile_id=excluded.previous_profile_id, selected_profile_id=excluded.selected_profile_id, expires_at_ms=excluded.expires_at_ms, status=excluded.status, last_error=NULL, created_at_ms=excluded.created_at_ms, updated_at_ms=excluded.updated_at_ms`, protocol.ModelRevertPending, nowMS, commandID)
	if err != nil {
		return fmt.Errorf("promote model revert: %w", err)
	}
	if affected, err := result.RowsAffected(); err != nil || affected != 1 {
		if err != nil {
			return err
		}
		return fmt.Errorf("model revert preparation for command %q not found", commandID)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM model_revert_preparation WHERE command_id=?`, commandID); err != nil {
		return fmt.Errorf("delete promoted model revert preparation: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit model revert promotion: %w", err)
	}
	return nil
}

// DeleteModelRevertPreparation removes recovery state after proving no new timer owns it.
func (s *Store) DeleteModelRevertPreparation(ctx context.Context, commandID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM model_revert_preparation WHERE command_id=?`, commandID)
	if err != nil {
		return fmt.Errorf("delete model revert preparation: %w", err)
	}
	return nil
}
