package pg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Sibuxiangx/loveace-go/server/internal/store"
)

const qrSessionCols = "id, challenge_id_hash, poll_secret_hash, client_name, platform, " +
	"sealed_eph_priv, status, user_id, attempts, expires_at, created_at"

func (s *Store) CreateQRAuthSession(ctx context.Context, q store.QRAuthSession) error {
	blob, err := json.Marshal(q.SealedEphPriv)
	if err != nil {
		return fmt.Errorf("pg: encode qr session key: %w", err)
	}
	_, err = s.pool.Exec(ctx, "INSERT INTO qr_auth_sessions("+qrSessionCols+") "+
		"VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)",
		q.ID, q.ChallengeIDHash, q.PollSecretHash, q.ClientName, q.Platform,
		string(blob), q.Status, q.UserID, q.Attempts, q.ExpiresAt, q.CreatedAt)
	if err != nil {
		return fmt.Errorf("pg: create qr session: %w", err)
	}
	return nil
}

func (s *Store) GetQRAuthSessionByChallengeHash(ctx context.Context, challengeHash string) (*store.QRAuthSession, error) {
	return s.getQRAuthSession(ctx, "WHERE challenge_id_hash = $1", challengeHash)
}

func (s *Store) GetQRAuthSessionByID(ctx context.Context, id string) (*store.QRAuthSession, error) {
	return s.getQRAuthSession(ctx, "WHERE id = $1", id)
}

func (s *Store) getQRAuthSession(ctx context.Context, where string, arg any) (*store.QRAuthSession, error) {
	row := s.pool.QueryRow(ctx, "SELECT "+qrSessionCols+" FROM qr_auth_sessions "+where, arg)
	q, err := scanQRAuthSession(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("pg: get qr session: %w", err)
	}
	return &q, nil
}

func scanQRAuthSession(row interface{ Scan(dest ...any) error }) (store.QRAuthSession, error) {
	var q store.QRAuthSession
	var blob []byte
	err := row.Scan(&q.ID, &q.ChallengeIDHash, &q.PollSecretHash, &q.ClientName, &q.Platform,
		&blob, &q.Status, &q.UserID, &q.Attempts, &q.ExpiresAt, &q.CreatedAt)
	if err != nil {
		return q, err
	}
	if len(blob) > 0 {
		if err := json.Unmarshal(blob, &q.SealedEphPriv); err != nil {
			return q, fmt.Errorf("decode qr session key: %w", err)
		}
	}
	return q, nil
}

// ClaimQRAuthSessionForVerify atomically moves pending -> verifying.
func (s *Store) ClaimQRAuthSessionForVerify(ctx context.Context, id string) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		"UPDATE qr_auth_sessions SET status = 'verifying' WHERE id = $1 AND status = 'pending'", id)
	if err != nil {
		return false, fmt.Errorf("pg: claim qr session: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ResetQRAuthSessionPending moves verifying -> pending.
func (s *Store) ResetQRAuthSessionPending(ctx context.Context, id string) error {
	if _, err := s.pool.Exec(ctx,
		"UPDATE qr_auth_sessions SET status = 'pending' WHERE id = $1 AND status = 'verifying'", id); err != nil {
		return fmt.Errorf("pg: reset qr session: %w", err)
	}
	return nil
}

// ApproveQRAuthSession moves a pending or verifying, unexpired session to
// approved, binds the user, and wipes the sealed ephemeral private key.
func (s *Store) ApproveQRAuthSession(ctx context.Context, id, userID string, at time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, "UPDATE qr_auth_sessions "+
		"SET status = 'approved', user_id = $2, sealed_eph_priv = '{}'::jsonb "+
		"WHERE id = $1 AND status IN ('pending', 'verifying') AND expires_at > $3",
		id, userID, at)
	if err != nil {
		return false, fmt.Errorf("pg: approve qr session: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ConsumeQRAuthSession atomically moves approved -> consumed.
func (s *Store) ConsumeQRAuthSession(ctx context.Context, id string) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		"UPDATE qr_auth_sessions SET status = 'consumed' WHERE id = $1 AND status = 'approved'", id)
	if err != nil {
		return false, fmt.Errorf("pg: consume qr session: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Store) IncrementQRAuthAttempts(ctx context.Context, id string) (int, error) {
	var attempts int
	err := s.pool.QueryRow(ctx,
		"UPDATE qr_auth_sessions SET attempts = attempts + 1 WHERE id = $1 RETURNING attempts", id).Scan(&attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, store.ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("pg: increment qr attempts: %w", err)
	}
	return attempts, nil
}

func (s *Store) PurgeQRAuthSessions(ctx context.Context, before time.Time) error {
	if _, err := s.pool.Exec(ctx, "DELETE FROM qr_auth_sessions WHERE expires_at < $1", before); err != nil {
		return fmt.Errorf("pg: purge qr sessions: %w", err)
	}
	return nil
}

const smartOfferingsCols = "term_code, payload_gzip, record_count, etag, " +
	"fetched_at, last_refresh_attempt_at, refresh_status"

func (s *Store) GetSmartOfferings(ctx context.Context, termCode string) (*store.SmartOfferingsCache, error) {
	var c store.SmartOfferingsCache
	var fetched, attempted *time.Time
	err := s.pool.QueryRow(ctx,
		"SELECT "+smartOfferingsCols+" FROM smart_offerings_cache WHERE term_code = $1", termCode).
		Scan(&c.TermCode, &c.PayloadGzip, &c.RecordCount, &c.ETag, &fetched, &attempted, &c.RefreshStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("pg: get smart offerings: %w", err)
	}
	c.FetchedAt = timeOrZero(fetched)
	c.LastRefreshAttemptAt = timeOrZero(attempted)
	return &c, nil
}

func (s *Store) UpsertSmartOfferings(ctx context.Context, c store.SmartOfferingsCache) error {
	payload := c.PayloadGzip
	if payload == nil {
		payload = []byte{}
	}
	_, err := s.pool.Exec(ctx, "INSERT INTO smart_offerings_cache("+smartOfferingsCols+") "+
		"VALUES ($1, $2, $3, $4, $5, $6, $7) "+
		"ON CONFLICT (term_code) DO UPDATE SET "+
		"payload_gzip = EXCLUDED.payload_gzip, record_count = EXCLUDED.record_count, "+
		"etag = EXCLUDED.etag, fetched_at = EXCLUDED.fetched_at, "+
		"last_refresh_attempt_at = EXCLUDED.last_refresh_attempt_at, refresh_status = EXCLUDED.refresh_status",
		c.TermCode, payload, c.RecordCount, c.ETag,
		nullableTime(c.FetchedAt), nullableTime(c.LastRefreshAttemptAt), c.RefreshStatus)
	if err != nil {
		return fmt.Errorf("pg: upsert smart offerings: %w", err)
	}
	return nil
}

func (s *Store) TouchSmartOfferingsAttempt(ctx context.Context, termCode string, at time.Time, status string) error {
	tag, err := s.pool.Exec(ctx,
		"UPDATE smart_offerings_cache SET last_refresh_attempt_at = $2, refresh_status = $3 "+
			"WHERE term_code = $1", termCode, at, status)
	if err != nil {
		return fmt.Errorf("pg: touch smart offerings attempt: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return nil
}

const smartUserSnapshotCols = "user_id, term_code, plan_id, student_schedule_json, schedule_fetched_at, " +
	"added_keys_json, removed_keys_json, using_class_curriculum, class_meta_json, " +
	"draft_updated_at, updated_at"

func (s *Store) GetSmartUserSnapshot(ctx context.Context, userID, termCode string) (*store.SmartUserSnapshot, error) {
	var u store.SmartUserSnapshot
	var sched, added, removed, classMeta []byte
	var schedAt, draftAt *time.Time
	err := s.pool.QueryRow(ctx,
		"SELECT "+smartUserSnapshotCols+" FROM smart_user_snapshots WHERE user_id = $1 AND term_code = $2",
		userID, termCode).
		Scan(&u.UserID, &u.TermCode, &u.PlanID, &sched, &schedAt,
			&added, &removed, &u.UsingClassCurriculum, &classMeta, &draftAt, &u.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("pg: get smart user snapshot: %w", err)
	}
	u.StudentScheduleJSON = sched
	u.AddedKeysJSON = added
	u.RemovedKeysJSON = removed
	u.ClassMetaJSON = classMeta
	u.ScheduleFetchedAt = schedAt
	u.DraftUpdatedAt = draftAt
	return &u, nil
}

func (s *Store) UpsertSmartUserScheduleSnapshot(ctx context.Context, userID, termCode string, scheduleJSON []byte, fetchedAt time.Time) error {
	now := time.Now()
	_, err := s.pool.Exec(ctx, "INSERT INTO smart_user_snapshots(user_id, term_code, student_schedule_json, "+
		"schedule_fetched_at, added_keys_json, removed_keys_json, updated_at) "+
		"VALUES ($1, $2, $3, $4, '[]'::jsonb, '[]'::jsonb, $5) "+
		"ON CONFLICT (user_id, term_code) DO UPDATE SET "+
		"student_schedule_json = EXCLUDED.student_schedule_json, "+
		"schedule_fetched_at = EXCLUDED.schedule_fetched_at, updated_at = EXCLUDED.updated_at",
		userID, termCode, jsonOrNull(scheduleJSON), nullableTime(fetchedAt), now)
	if err != nil {
		return fmt.Errorf("pg: upsert smart user schedule: %w", err)
	}
	return nil
}

func (s *Store) UpsertSmartUserDraft(ctx context.Context, userID, termCode, planID string, addedKeysJSON, removedKeysJSON []byte, usingClass bool, classMetaJSON []byte, draftAt time.Time) error {
	now := time.Now()
	_, err := s.pool.Exec(ctx, "INSERT INTO smart_user_snapshots(user_id, term_code, plan_id, added_keys_json, "+
		"removed_keys_json, using_class_curriculum, class_meta_json, draft_updated_at, updated_at) "+
		"VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) "+
		"ON CONFLICT (user_id, term_code) DO UPDATE SET "+
		"plan_id = EXCLUDED.plan_id, added_keys_json = EXCLUDED.added_keys_json, "+
		"removed_keys_json = EXCLUDED.removed_keys_json, "+
		"using_class_curriculum = EXCLUDED.using_class_curriculum, class_meta_json = EXCLUDED.class_meta_json, "+
		"draft_updated_at = EXCLUDED.draft_updated_at, updated_at = EXCLUDED.updated_at",
		userID, termCode, planID, jsonArrayOrEmpty(addedKeysJSON), jsonArrayOrEmpty(removedKeysJSON),
		usingClass, jsonOrNull(classMetaJSON), nullableTime(draftAt), now)
	if err != nil {
		return fmt.Errorf("pg: upsert smart user draft: %w", err)
	}
	return nil
}

func (s *Store) GetSmartPlanSnapshot(ctx context.Context, userID, planKey string) (*store.SmartPlanSnapshot, error) {
	var p store.SmartPlanSnapshot
	err := s.pool.QueryRow(ctx,
		"SELECT user_id, plan_key, outcome_json, fetched_at FROM smart_plan_snapshots "+
			"WHERE user_id = $1 AND plan_key = $2", userID, planKey).
		Scan(&p.UserID, &p.PlanKey, &p.OutcomeJSON, &p.FetchedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("pg: get smart plan snapshot: %w", err)
	}
	return &p, nil
}

func (s *Store) UpsertSmartPlanSnapshot(ctx context.Context, snap store.SmartPlanSnapshot) error {
	outcome := snap.OutcomeJSON
	if len(outcome) == 0 {
		outcome = []byte("{}")
	}
	_, err := s.pool.Exec(ctx,
		"INSERT INTO smart_plan_snapshots(user_id, plan_key, outcome_json, fetched_at) "+
			"VALUES ($1, $2, $3, $4) "+
			"ON CONFLICT (user_id, plan_key) DO UPDATE SET "+
			"outcome_json = EXCLUDED.outcome_json, fetched_at = EXCLUDED.fetched_at",
		snap.UserID, snap.PlanKey, string(outcome), snap.FetchedAt)
	if err != nil {
		return fmt.Errorf("pg: upsert smart plan snapshot: %w", err)
	}
	return nil
}

func (s *Store) ListSmartOfferingPopularity(ctx context.Context, termCode string, minCount int) ([]store.SmartOfferingPopularity, error) {
	rows, err := s.pool.Query(ctx,
		"SELECT added_keys_json FROM smart_user_snapshots WHERE term_code = $1 AND NOT using_class_curriculum",
		termCode)
	if err != nil {
		return nil, fmt.Errorf("pg: list smart popular offerings: %w", err)
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("pg: scan smart user snapshot keys: %w", err)
		}
		addPopularKeys(counts, raw)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pg: iterate smart popular offerings: %w", err)
	}
	return sortedPopularity(counts, minCount), nil
}

func addPopularKeys(counts map[string]int, raw []byte) {
	var keys []string
	if err := json.Unmarshal(raw, &keys); err != nil {
		return
	}
	seen := map[string]bool{}
	for _, k := range keys {
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		counts[k]++
	}
}

func sortedPopularity(counts map[string]int, minCount int) []store.SmartOfferingPopularity {
	out := make([]store.SmartOfferingPopularity, 0, len(counts))
	for k, n := range counts {
		if n >= minCount {
			out = append(out, store.SmartOfferingPopularity{CourseKey: k, Count: n})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].CourseKey < out[j].CourseKey
	})
	return out
}

func jsonOrNull(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return string(b)
}

func jsonArrayOrEmpty(b []byte) string {
	if len(b) == 0 {
		return "[]"
	}
	return string(b)
}
