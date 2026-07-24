package store

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/shippingbytes/metallo/internal/store/storedb"
)

// ErrTokenInvalid is returned by ConsumeInspectionToken when the presented
// token is unknown, expired, or already spent — the single 401-worthy signal,
// deliberately undifferentiated so a caller cannot probe which tokens exist.
var ErrTokenInvalid = errors.New("store: inspection token invalid, expired, or already used")

// --- Audit ---

// AuditEntry is the domain-shaped view of an audit_entries row
// (docs/02-architecture.md §6: "append-only log of every mutating call").
type AuditEntry struct {
	ID        uuid.UUID       `json:"id"`
	At        time.Time       `json:"at"`
	Principal string          `json:"principal"`
	Role      string          `json:"role"`
	Method    string          `json:"method"`
	Path      string          `json:"path"`
	Status    int             `json:"status"`
	Detail    json.RawMessage `json:"detail,omitempty"`
}

// InsertAuditEntryParams is the input to InsertAuditEntry. Detail carries a
// route-specific, secret-free summary (e.g. {"targets": 3}); never a request
// body verbatim (docs/02-architecture.md §6).
type InsertAuditEntryParams struct {
	Principal string
	Role      string
	Method    string
	Path      string
	Status    int
	Detail    json.RawMessage
}

// InsertAuditEntry appends one audit row.
func (s *Store) InsertAuditEntry(ctx context.Context, p InsertAuditEntryParams) (AuditEntry, error) {
	row, err := s.q.InsertAuditEntry(ctx, storedb.InsertAuditEntryParams{
		Principal: p.Principal,
		Role:      p.Role,
		Method:    p.Method,
		Path:      p.Path,
		Status:    int32(p.Status),
		Detail:    []byte(p.Detail),
	})
	if err != nil {
		return AuditEntry{}, fmt.Errorf("inserting audit entry: %w", err)
	}
	return auditFromRow(row), nil
}

// ListAuditEntries returns the newest `limit` audit rows, most recent first.
func (s *Store) ListAuditEntries(ctx context.Context, limit int) ([]AuditEntry, error) {
	rows, err := s.q.ListAuditEntries(ctx, int32(limit))
	if err != nil {
		return nil, fmt.Errorf("listing audit entries: %w", err)
	}
	out := make([]AuditEntry, 0, len(rows))
	for _, r := range rows {
		out = append(out, auditFromRow(r))
	}
	return out, nil
}

func auditFromRow(r storedb.AuditEntry) AuditEntry {
	return AuditEntry{
		ID:        fromPgUUID(r.ID),
		At:        fromPgTimestamptz(r.At),
		Principal: r.Principal,
		Role:      r.Role,
		Method:    r.Method,
		Path:      r.Path,
		Status:    int(r.Status),
		Detail:    json.RawMessage(r.Detail),
	}
}

// --- Inspection tokens ---

// InspectionToken is the domain-shaped view of an inspection_tokens row. The
// plaintext token is never stored or returned here — only its hash and
// metadata.
type InspectionToken struct {
	ID        uuid.UUID  `json:"id"`
	CreatedBy string     `json:"created_by"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt time.Time  `json:"expires_at"`
	UsedAt    *time.Time `json:"used_at,omitempty"`
}

// hashInspectionToken returns the SHA-256 of a plaintext token — the only form
// ever persisted or compared against.
func hashInspectionToken(plaintext string) []byte {
	sum := sha256.Sum256([]byte(plaintext))
	return sum[:]
}

// CreateInspectionToken stores the SHA-256 hash of plaintext with the given
// creator and TTL, returning the row metadata. The caller already holds the
// plaintext (it generated it) and must return it to the API caller exactly
// once — this method never sees or stores it in the clear.
func (s *Store) CreateInspectionToken(ctx context.Context, plaintext, createdBy string, ttl time.Duration) (InspectionToken, error) {
	expires := pgtype.Timestamptz{Time: time.Now().Add(ttl), Valid: true}
	row, err := s.q.CreateInspectionToken(ctx, storedb.CreateInspectionTokenParams{
		TokenHash: hashInspectionToken(plaintext),
		CreatedBy: createdBy,
		ExpiresAt: expires,
	})
	if err != nil {
		return InspectionToken{}, fmt.Errorf("creating inspection token: %w", err)
	}
	return inspectionTokenFromRow(row), nil
}

// ConsumeInspectionToken validates plaintext against a stored, unexpired,
// unused token and marks it used in one atomic statement (single-use). It
// returns ErrTokenInvalid for any failure mode — unknown, expired, or spent —
// without distinguishing them. A constant-time compare guards the final
// accept decision even though the lookup is by hash equality
// (docs/02-architecture.md §6: constant-time compare on use).
func (s *Store) ConsumeInspectionToken(ctx context.Context, plaintext string) (InspectionToken, error) {
	want := hashInspectionToken(plaintext)
	row, err := s.q.ConsumeInspectionToken(ctx, want)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return InspectionToken{}, ErrTokenInvalid
		}
		return InspectionToken{}, fmt.Errorf("consuming inspection token: %w", err)
	}
	if subtle.ConstantTimeCompare(row.TokenHash, want) != 1 {
		// Unreachable given the WHERE clause, but the constant-time check is
		// the contract's belt-and-suspenders on the accept path.
		return InspectionToken{}, ErrTokenInvalid
	}
	return inspectionTokenFromRow(row), nil
}

func inspectionTokenFromRow(r storedb.InspectionToken) InspectionToken {
	return InspectionToken{
		ID:        fromPgUUID(r.ID),
		CreatedBy: r.CreatedBy,
		CreatedAt: fromPgTimestamptz(r.CreatedAt),
		ExpiresAt: fromPgTimestamptz(r.ExpiresAt),
		UsedAt:    optionalTimestamptz(r.UsedAt),
	}
}
