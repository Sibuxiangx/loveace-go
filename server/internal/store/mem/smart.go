package mem

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/Sibuxiangx/loveace-go/server/internal/store"
	"github.com/Sibuxiangx/loveace-go/server/internal/vault"
)

func smartKey(a, b string) string { return a + "\x00" + b }

func cloneTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	cp := *t
	return &cp
}

func copyQRSession(q *store.QRAuthSession) *store.QRAuthSession {
	cp := *q
	return &cp
}

func (s *Store) CreateQRAuthSession(_ context.Context, q store.QRAuthSession) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, other := range s.qrSessions {
		if other.ChallengeIDHash == q.ChallengeIDHash {
			return errors.New("store: qr challenge already in use")
		}
	}
	cp := q
	s.qrSessions[q.ID] = &cp
	return nil
}

func (s *Store) GetQRAuthSessionByChallengeHash(_ context.Context, challengeHash string) (*store.QRAuthSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, q := range s.qrSessions {
		if q.ChallengeIDHash == challengeHash {
			return copyQRSession(q), nil
		}
	}
	return nil, store.ErrNotFound
}

func (s *Store) GetQRAuthSessionByID(_ context.Context, id string) (*store.QRAuthSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q, ok := s.qrSessions[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	return copyQRSession(q), nil
}

func (s *Store) ClaimQRAuthSessionForVerify(_ context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q, ok := s.qrSessions[id]
	if !ok || q.Status != store.QRSessionPending {
		return false, nil
	}
	q.Status = store.QRSessionVerifying
	return true, nil
}

func (s *Store) ResetQRAuthSessionPending(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if q, ok := s.qrSessions[id]; ok && q.Status == store.QRSessionVerifying {
		q.Status = store.QRSessionPending
	}
	return nil
}

func (s *Store) ApproveQRAuthSession(_ context.Context, id, userID string, at time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q, ok := s.qrSessions[id]
	if !ok || (q.Status != store.QRSessionPending && q.Status != store.QRSessionVerifying) || !at.Before(q.ExpiresAt) {
		return false, nil
	}
	q.Status = store.QRSessionApproved
	q.UserID = userID
	q.SealedEphPriv = vault.Stored{}
	return true, nil
}

func (s *Store) ConsumeQRAuthSession(_ context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q, ok := s.qrSessions[id]
	if !ok || q.Status != store.QRSessionApproved {
		return false, nil
	}
	q.Status = store.QRSessionConsumed
	return true, nil
}

func (s *Store) IncrementQRAuthAttempts(_ context.Context, id string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q, ok := s.qrSessions[id]
	if !ok {
		return 0, store.ErrNotFound
	}
	q.Attempts++
	return q.Attempts, nil
}

func (s *Store) PurgeQRAuthSessions(_ context.Context, before time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, q := range s.qrSessions {
		if q.ExpiresAt.Before(before) {
			delete(s.qrSessions, id)
		}
	}
	return nil
}

func (s *Store) GetSmartOfferings(_ context.Context, termCode string) (*store.SmartOfferingsCache, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.offerings[termCode]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *c
	cp.PayloadGzip = append([]byte(nil), c.PayloadGzip...)
	return &cp, nil
}

func (s *Store) UpsertSmartOfferings(_ context.Context, c store.SmartOfferingsCache) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := c
	cp.PayloadGzip = append([]byte(nil), c.PayloadGzip...)
	if cp.PayloadGzip == nil {
		cp.PayloadGzip = []byte{}
	}
	s.offerings[c.TermCode] = &cp
	return nil
}

func (s *Store) TouchSmartOfferingsAttempt(_ context.Context, termCode string, at time.Time, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.offerings[termCode]
	if !ok {
		return store.ErrNotFound
	}
	c.LastRefreshAttemptAt = at
	c.RefreshStatus = status
	return nil
}

func (s *Store) GetSmartUserSnapshot(_ context.Context, userID, termCode string) (*store.SmartUserSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.smartUsers[smartKey(userID, termCode)]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *u
	cp.StudentScheduleJSON = append([]byte(nil), u.StudentScheduleJSON...)
	cp.AddedKeysJSON = append([]byte(nil), u.AddedKeysJSON...)
	cp.RemovedKeysJSON = append([]byte(nil), u.RemovedKeysJSON...)
	cp.ClassMetaJSON = append([]byte(nil), u.ClassMetaJSON...)
	cp.ScheduleFetchedAt = cloneTimePtr(u.ScheduleFetchedAt)
	cp.DraftUpdatedAt = cloneTimePtr(u.DraftUpdatedAt)
	return &cp, nil
}

func (s *Store) UpsertSmartUserScheduleSnapshot(_ context.Context, userID, termCode string, scheduleJSON []byte, fetchedAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := smartKey(userID, termCode)
	now := time.Now()
	u, ok := s.smartUsers[key]
	if !ok {
		u = &store.SmartUserSnapshot{
			UserID:          userID,
			TermCode:        termCode,
			AddedKeysJSON:   []byte("[]"),
			RemovedKeysJSON: []byte("[]"),
		}
		s.smartUsers[key] = u
	}
	u.StudentScheduleJSON = append([]byte(nil), scheduleJSON...)
	if fetchedAt.IsZero() {
		u.ScheduleFetchedAt = nil
	} else {
		at := fetchedAt
		u.ScheduleFetchedAt = &at
	}
	u.UpdatedAt = now
	return nil
}

func (s *Store) UpsertSmartUserDraft(_ context.Context, userID, termCode, planID string, addedKeysJSON, removedKeysJSON []byte, usingClass bool, classMetaJSON []byte, draftAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := smartKey(userID, termCode)
	now := time.Now()
	u, ok := s.smartUsers[key]
	if !ok {
		u = &store.SmartUserSnapshot{UserID: userID, TermCode: termCode}
		s.smartUsers[key] = u
	}
	u.PlanID = planID
	if len(addedKeysJSON) == 0 {
		addedKeysJSON = []byte("[]")
	}
	if len(removedKeysJSON) == 0 {
		removedKeysJSON = []byte("[]")
	}
	u.AddedKeysJSON = append([]byte(nil), addedKeysJSON...)
	u.RemovedKeysJSON = append([]byte(nil), removedKeysJSON...)
	u.UsingClassCurriculum = usingClass
	if len(classMetaJSON) == 0 {
		u.ClassMetaJSON = nil
	} else {
		u.ClassMetaJSON = append([]byte(nil), classMetaJSON...)
	}
	if draftAt.IsZero() {
		u.DraftUpdatedAt = nil
	} else {
		at := draftAt
		u.DraftUpdatedAt = &at
	}
	u.UpdatedAt = now
	return nil
}

func (s *Store) GetSmartPlanSnapshot(_ context.Context, userID, planKey string) (*store.SmartPlanSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.smartPlans[smartKey(userID, planKey)]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *p
	cp.OutcomeJSON = append([]byte(nil), p.OutcomeJSON...)
	return &cp, nil
}

func (s *Store) UpsertSmartPlanSnapshot(_ context.Context, snap store.SmartPlanSnapshot) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := snap
	cp.OutcomeJSON = append([]byte(nil), snap.OutcomeJSON...)
	if len(cp.OutcomeJSON) == 0 {
		cp.OutcomeJSON = []byte("{}")
	}
	s.smartPlans[smartKey(snap.UserID, snap.PlanKey)] = &cp
	return nil
}

func (s *Store) ListSmartOfferingPopularity(_ context.Context, termCode string, minCount int) ([]store.SmartOfferingPopularity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	counts := map[string]int{}
	for _, u := range s.smartUsers {
		if u.TermCode != termCode || u.UsingClassCurriculum {
			continue
		}
		var keys []string
		if err := json.Unmarshal(u.AddedKeysJSON, &keys); err != nil {
			continue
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
	return out, nil
}
