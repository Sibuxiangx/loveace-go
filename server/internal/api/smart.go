package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"golang.org/x/sync/singleflight"

	"github.com/Sibuxiangx/loveace-go/core/services/jwc"
	"github.com/Sibuxiangx/loveace-go/server/internal/dto"
	"github.com/Sibuxiangx/loveace-go/server/internal/store"
	"github.com/Sibuxiangx/loveace-go/server/internal/token"
)

// Smart schedule surface (Phase 1C): shared course-offering cache,
// bootstrap, plan completion, personal schedule with snapshot fallback,
// draft cloud sync, privacy-preserving popularity and class curriculum.

const (
	smartOfferingsFreshTTL        = 20 * time.Minute
	smartOfferingsRefreshCooldown = 5 * time.Minute
)

// smartReads is the school surface the smart endpoints read through.
// *school.Manager serves students; tests inject a mock.
type smartReads interface {
	Terms(ctx context.Context, userID, deviceID string) ([]jwc.TermItem, error)
	CourseScheduleTerms(ctx context.Context, userID, deviceID string) ([]jwc.TermItem, error)
	CourseScheduleForTerm(ctx context.Context, userID, deviceID, termCode string) ([]jwc.CourseScheduleRecord, error)
	PlanCompletionForPlan(ctx context.Context, userID, deviceID string, planID *string) (*jwc.PlanCompletionOutcome, error)
	Timetable(ctx context.Context, userID, deviceID, termCode string) (*jwc.StudentScheduleResponse, error)
	ClassTerms(ctx context.Context, userID, deviceID string) ([]jwc.TermItem, error)
	ClassDepartments(ctx context.Context, userID, deviceID string) ([]jwc.ClassCurriculumOption, error)
	ClassSubjects(ctx context.Context, userID, deviceID, departmentCode string) ([]jwc.ClassCurriculumOption, error)
	ClassClasses(ctx context.Context, userID, deviceID, planCode, departmentCode string, subjectCode *string) ([]jwc.ClassCurriculumClassOption, error)
	ClassCurriculum(ctx context.Context, userID, deviceID, planCode, classCode string) ([]jwc.CourseScheduleRecord, error)
}

// smartOfferingsSF serialises offering fetches per term.
var smartOfferingsSF singleflight.Group

// webVersionMiddleware stamps the configured web version headers on every
// response (empty config values emit no header).
func (s *Server) webVersionMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.deps.Cfg.WebMinVersion != "" {
			w.Header().Set("X-Web-Min-Version", s.deps.Cfg.WebMinVersion)
		}
		if s.deps.Cfg.WebLatestVersion != "" {
			w.Header().Set("X-Web-Latest-Version", s.deps.Cfg.WebLatestVersion)
		}
		next.ServeHTTP(w, r)
	})
}

// smartReadsOverride is a test hook: when non-nil it replaces the school
// read source (and skips ensureSession) so mock smartReads can be injected.
var smartReadsOverride smartReads

// smartSource picks the school read source; the review account is
// answered from empty fixtures without touching the school.
func (s *Server) smartSource(ctx context.Context, claims token.AccessClaims) (smartReads, bool, error) {
	if smartReadsOverride != nil {
		return smartReadsOverride, false, nil
	}
	if s.reviewed(ctx, claims.UserID) {
		return nil, true, nil
	}
	if err := s.ensureSession(ctx, claims.UserID, claims.DeviceID); err != nil {
		return nil, false, err
	}
	return s.deps.School, false, nil
}

func wantRefresh(v string) bool {
	return v == "1" || strings.EqualFold(v, "true")
}

func (s *Server) liveMeta(ctx context.Context, userID, deviceID string, src smartReads, fetched time.Time, source string, stale bool) dto.Meta {
	return dto.Meta{FetchedAt: dto.FetchedAt(fetched), Stale: stale, Source: source}
}

// ---- A. shared course offerings cache ----

type smartOfferingsData struct {
	TermCode           string                     `json:"term_code"`
	FetchedAt          string                     `json:"fetched_at"`
	FetchedAtMs        int64                      `json:"fetched_at_ms"`
	CapacityMayBeStale bool                       `json:"capacity_may_be_stale,omitempty"`
	ManualOnly         bool                       `json:"manual_only,omitempty"`
	Records            []jwc.CourseScheduleRecord `json:"records"`
}

type smartOfferingsOutput struct {
	Status       int
	ETag         string `header:"ETag"`
	CacheControl string `header:"Cache-Control"`
	Body         dto.Envelope
}

type smartOfferingsInput struct {
	RawAuthorization string `header:"Authorization" required:"false"`
	Term             string `query:"term" required:"false"`
	Refresh          string `query:"refresh" required:"false"`
	IfNoneMatch      string `header:"If-None-Match" required:"false"`
}

func (s *Server) fetchOfferings(ctx context.Context, src smartReads, userID, deviceID, term string) (*store.SmartOfferingsCache, error) {
	v, err, _ := smartOfferingsSF.Do("offerings:"+term, func() (any, error) {
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
		defer cancel()
		recs, err := src.CourseScheduleForTerm(fetchCtx, userID, deviceID, term)
		if err != nil {
			return nil, err
		}
		if len(recs) == 0 {
			return nil, errors.New("courseSchedule: empty offerings")
		}
		c, err := buildSmartOfferingsCache(term, recs, s.now(), "ok")
		if err != nil {
			return nil, err
		}
		if err := s.deps.Store.UpsertSmartOfferings(fetchCtx, c); err != nil {
			return nil, err
		}
		return &c, nil
	})
	if err != nil {
		touchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = s.deps.Store.TouchSmartOfferingsAttempt(touchCtx, term, s.now(), "error")
		return nil, err
	}
	return v.(*store.SmartOfferingsCache), nil
}

func decodeOfferings(c *store.SmartOfferingsCache) (smartOfferingsData, error) {
	var data smartOfferingsData
	zr, err := gzip.NewReader(bytes.NewReader(c.PayloadGzip))
	if err != nil {
		return data, err
	}
	defer zr.Close()
	raw, err := io.ReadAll(zr)
	if err != nil {
		return data, err
	}
	var recs []jwc.CourseScheduleRecord
	if err := json.Unmarshal(raw, &recs); err != nil {
		return data, err
	}
	if recs == nil {
		recs = []jwc.CourseScheduleRecord{}
	}
	data = smartOfferingsData{
		TermCode:    c.TermCode,
		FetchedAt:   dto.FetchedAt(c.FetchedAt),
		FetchedAtMs: c.FetchedAt.UnixMilli(),
		Records:     recs,
	}
	return data, nil
}

func offeringsOutput(status int, etag string, data smartOfferingsData, meta dto.Meta) *smartOfferingsOutput {
	return &smartOfferingsOutput{
		Status:       status,
		ETag:         etag,
		CacheControl: "private, max-age=60",
		Body:         dto.Envelope{Data: data, Meta: meta},
	}
}

// ---- B. bootstrap ----

type smartBootstrapData struct {
	UserID           string         `json:"user_id"`
	AccountMasked    string         `json:"account_masked"`
	Terms            []jwc.TermItem `json:"terms"`
	MinWebVersion    string         `json:"min_web_version"`
	LatestWebVersion string         `json:"latest_web_version"`
}

// ---- C. plan completion ----

type smartPlanInput struct {
	RawAuthorization string `header:"Authorization" required:"false"`
	PlanID           string `query:"plan_id" required:"false"`
	Refresh          string `query:"refresh" required:"false"`
}

type smartPlanValue struct {
	Data   any    `json:"data"`
	Stale  bool   `json:"stale"`
	Source string `json:"source"`
}

// ---- D. schedule ----

type smartScheduleInput struct {
	RawAuthorization string `header:"Authorization" required:"false"`
	Term             string `query:"term" required:"false"`
	Refresh          string `query:"refresh" required:"false"`
}

// ---- E. draft ----

type smartDraftBody struct {
	TermCode             string          `json:"term_code" required:"false"`
	PlanID               string          `json:"plan_id" required:"false"`
	AddedKeys            []string        `json:"added_keys" required:"false"`
	RemovedKeys          []string        `json:"removed_keys" required:"false"`
	UsingClassCurriculum bool            `json:"using_class_curriculum" required:"false"`
	ClassMeta            json.RawMessage `json:"class_meta" required:"false"`
}

type smartDraftGetInput struct {
	RawAuthorization string `header:"Authorization" required:"false"`
	Term             string `query:"term" required:"false"`
}

type smartDraftPutInput struct {
	RawAuthorization string `header:"Authorization" required:"false"`
	Body             smartDraftBody
}

type smartDraftView struct {
	TermCode             string          `json:"term_code"`
	PlanID               string          `json:"plan_id"`
	AddedKeys            []string        `json:"added_keys"`
	RemovedKeys          []string        `json:"removed_keys"`
	UsingClassCurriculum bool            `json:"using_class_curriculum"`
	ClassMeta            json.RawMessage `json:"class_meta"`
	UpdatedAt            *string         `json:"updated_at"`
}

func emptyDraft(term string) smartDraftView {
	return smartDraftView{
		TermCode:    term,
		PlanID:      "",
		AddedKeys:   []string{},
		RemovedKeys: []string{},
		ClassMeta:   json.RawMessage("null"),
		UpdatedAt:   nil,
	}
}

func draftFromSnapshot(snap *store.SmartUserSnapshot, term string) smartDraftView {
	v := emptyDraft(term)
	if snap == nil {
		return v
	}
	v.TermCode = snap.TermCode
	v.PlanID = snap.PlanID
	if len(snap.AddedKeysJSON) > 0 {
		_ = json.Unmarshal(snap.AddedKeysJSON, &v.AddedKeys)
	}
	if len(snap.RemovedKeysJSON) > 0 {
		_ = json.Unmarshal(snap.RemovedKeysJSON, &v.RemovedKeys)
	}
	if v.AddedKeys == nil {
		v.AddedKeys = []string{}
	}
	if v.RemovedKeys == nil {
		v.RemovedKeys = []string{}
	}
	v.UsingClassCurriculum = snap.UsingClassCurriculum
	if len(snap.ClassMetaJSON) > 0 {
		v.ClassMeta = json.RawMessage(snap.ClassMetaJSON)
	} else {
		v.ClassMeta = json.RawMessage("null")
	}
	if snap.DraftUpdatedAt != nil {
		ts := dto.FetchedAt(*snap.DraftUpdatedAt)
		v.UpdatedAt = &ts
	}
	return v
}

// ---- F. popularity ----

type smartPopularityInput struct {
	RawAuthorization string `header:"Authorization" required:"false"`
	Term             string `query:"term" required:"false"`
}

type smartPopularityData struct {
	TermCode string         `json:"term_code"`
	Counts   map[string]int `json:"counts"`
}

// ---- G. class curriculum ----

type smartClassSubjectInput struct {
	RawAuthorization string `header:"Authorization" required:"false"`
	Department       string `query:"department" required:"false"`
}

type smartClassClassesInput struct {
	RawAuthorization string `header:"Authorization" required:"false"`
	PlanCode         string `query:"plan_code" required:"false"`
	Department       string `query:"department" required:"false"`
	Subject          string `query:"subject" required:"false"`
}

type smartClassCoursesInput struct {
	RawAuthorization string `header:"Authorization" required:"false"`
	PlanCode         string `query:"plan_code" required:"false"`
	ClassCode        string `query:"class_code" required:"false"`
}

// registerSmart wires the /v1/me/smart/* and admin smart endpoints.
func (s *Server) registerSmart(api huma.API) {
	// GET /v1/me/smart/offerings
	huma.Register(api, huma.Operation{
		OperationID: "smart-offerings",
		Summary:     "Shared course offerings cache for a term",
		Method:      http.MethodGet,
		Path:        "/v1/me/smart/offerings",
		Tags:        []string{"smart"},
	}, func(ctx context.Context, in *smartOfferingsInput) (*smartOfferingsOutput, error) {
		claims, err := s.authenticate(ctx, in.RawAuthorization)
		if err != nil {
			return nil, err
		}
		term := strings.TrimSpace(in.Term)
		if term == "" {
			return nil, newProblem(http.StatusUnprocessableEntity, "invalid_argument", "缺少学期代码 term")
		}
		now := s.now()
		if s.deps.Cfg.SmartOfferingsManualOnly {
			if s.reviewed(ctx, claims.UserID) {
				data := smartOfferingsData{
					TermCode:           term,
					FetchedAt:          dto.FetchedAt(now),
					FetchedAtMs:        now.UnixMilli(),
					CapacityMayBeStale: true,
					ManualOnly:         true,
					Records:            []jwc.CourseScheduleRecord{},
				}
				return offeringsOutput(http.StatusOK, "", data, dto.Meta{FetchedAt: dto.FetchedAt(now), Stale: true, Source: "pinned"}), nil
			}
			cached, err := s.deps.Store.GetSmartOfferings(ctx, term)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return nil, mapErr(err)
			}
			if errors.Is(err, store.ErrNotFound) || cached == nil || len(cached.PayloadGzip) == 0 || cached.RecordCount == 0 {
				if seed, ok := loadEmbeddedOfferings(term); ok {
					cached = seed
				} else {
					cached = nil
				}
			}
			if cached == nil {
				return nil, newProblem(http.StatusServiceUnavailable, "temporarily_unavailable", "该学期暂无已固定的开课数据，请等待管理员手动更新")
			}
			if in.IfNoneMatch != "" && in.IfNoneMatch == cached.ETag {
				return &smartOfferingsOutput{Status: http.StatusNotModified, ETag: cached.ETag, CacheControl: "private, max-age=60"}, nil
			}
			data, derr := decodeOfferings(cached)
			if derr != nil {
				return nil, mapErr(derr)
			}
			data.CapacityMayBeStale = true
			data.ManualOnly = true
			return offeringsOutput(http.StatusOK, cached.ETag, data, dto.Meta{FetchedAt: dto.FetchedAt(cached.FetchedAt), Stale: true, Source: "pinned"}), nil
		}

		src, review, err := s.smartSource(ctx, claims)
		if err != nil {
			return nil, err
		}
		if review {
			data := smartOfferingsData{TermCode: term, FetchedAt: dto.FetchedAt(now), FetchedAtMs: now.UnixMilli(), Records: []jwc.CourseScheduleRecord{}}
			return offeringsOutput(http.StatusOK, "", data, dto.Meta{FetchedAt: dto.FetchedAt(now), Stale: false, Source: "live"}), nil
		}
		cached, err := s.deps.Store.GetSmartOfferings(ctx, term)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, mapErr(err)
		}
		if errors.Is(err, store.ErrNotFound) {
			cached = nil
		}
		force := wantRefresh(in.Refresh)
		if cached == nil || len(cached.PayloadGzip) == 0 || cached.RecordCount == 0 {
			c, err := s.fetchOfferings(ctx, src, claims.UserID, claims.DeviceID, term)
			if err != nil {
				if seed, ok := loadEmbeddedOfferings(term); ok {
					data, derr := decodeOfferings(seed)
					if derr != nil {
						return nil, mapErr(derr)
					}
					data.CapacityMayBeStale = true
					return offeringsOutput(http.StatusOK, seed.ETag, data, dto.Meta{FetchedAt: dto.FetchedAt(seed.FetchedAt), Stale: true, Source: "pinned"}), nil
				}
				return nil, mapErr(err)
			}
			data, err := decodeOfferings(c)
			if err != nil {
				return nil, mapErr(err)
			}
			return offeringsOutput(http.StatusOK, c.ETag, data, dto.Meta{FetchedAt: dto.FetchedAt(c.FetchedAt), Stale: false, Source: "live"}), nil
		}

		age := now.Sub(cached.FetchedAt)
		if force && age >= smartOfferingsRefreshCooldown {
			c, err := s.fetchOfferings(ctx, src, claims.UserID, claims.DeviceID, term)
			if err == nil {
				if data, derr := decodeOfferings(c); derr == nil {
					return offeringsOutput(http.StatusOK, c.ETag, data, dto.Meta{FetchedAt: dto.FetchedAt(c.FetchedAt), Stale: false, Source: "live"}), nil
				}
			}
			// School failed: fall back to the cached snapshot, flagged stale.
			data, derr := decodeOfferings(cached)
			if derr != nil {
				return nil, mapErr(derr)
			}
			data.CapacityMayBeStale = true
			return offeringsOutput(http.StatusOK, cached.ETag, data, dto.Meta{FetchedAt: dto.FetchedAt(cached.FetchedAt), Stale: true, Source: "snapshot"}), nil
		}

		if age < smartOfferingsFreshTTL {
			data, derr := decodeOfferings(cached)
			if derr != nil {
				return nil, mapErr(derr)
			}
			if !force && in.IfNoneMatch != "" && in.IfNoneMatch == cached.ETag {
				return &smartOfferingsOutput{Status: http.StatusNotModified, ETag: cached.ETag, CacheControl: "private, max-age=60"}, nil
			}
			return offeringsOutput(http.StatusOK, cached.ETag, data, dto.Meta{FetchedAt: dto.FetchedAt(cached.FetchedAt), Stale: false, Source: "cache"}), nil
		}

		// Stale: serve immediately, refresh in the background (throttled by
		// the same 5-minute cooldown so a broken school isn't hammered).
		data, derr := decodeOfferings(cached)
		if derr != nil {
			return nil, mapErr(derr)
		}
		data.CapacityMayBeStale = true
		if now.Sub(cached.LastRefreshAttemptAt) >= smartOfferingsRefreshCooldown {
			userID, deviceID := claims.UserID, claims.DeviceID
			fetchSrc := src
			go func() {
				bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
				defer cancel()
				_ = s.deps.Store.TouchSmartOfferingsAttempt(bg, term, s.now(), "started")
				_, _ = s.fetchOfferings(bg, fetchSrc, userID, deviceID, term)
			}()
		}
		return offeringsOutput(http.StatusOK, cached.ETag, data, dto.Meta{FetchedAt: dto.FetchedAt(cached.FetchedAt), Stale: true, Source: "cache"}), nil
	})

	// POST /v1/admin/smart/offerings/{term}/refresh
	type adminRefreshBody struct {
		UserID string `json:"user_id" required:"false"`
	}
	type adminRefreshInput struct {
		RawAuthorization string `header:"Authorization" required:"false"`
		Term             string `path:"term"`
		Body             *adminRefreshBody
	}
	type adminRefreshData struct {
		TermCode    string `json:"term_code"`
		RecordCount int    `json:"record_count"`
		ETag        string `json:"etag"`
		FetchedAt   string `json:"fetched_at"`
	}
	huma.Register(api, huma.Operation{
		OperationID: "admin-smart-offerings-refresh",
		Summary:     "Refresh the shared offerings cache for a term",
		Method:      http.MethodPost,
		Path:        "/v1/admin/smart/offerings/{term}/refresh",
		Tags:        []string{"admin"},
	}, func(ctx context.Context, in *adminRefreshInput) (*Output[dto.Envelope], error) {
		if err := s.adminAuthz(in.RawAuthorization); err != nil {
			return nil, err
		}
		term := strings.TrimSpace(in.Term)
		if term == "" {
			return nil, newProblem(http.StatusUnprocessableEntity, "invalid_argument", "缺少学期代码 term")
		}
		var userID string
		if in.Body != nil {
			userID = in.Body.UserID
		}
		if userID == "" {
			ids, err := s.deps.Store.ListCredentialUserIDs(ctx, 5)
			if err != nil {
				return nil, mapErr(err)
			}
			for _, id := range ids {
				if s.reviewed(ctx, id) {
					continue
				}
				if err := s.ensureSession(ctx, id, ""); err == nil {
					userID = id
					break
				}
			}
		}
		if userID == "" {
			return nil, newProblem(http.StatusServiceUnavailable, "temporarily_unavailable", "没有可用的学校会话")
		}
		if s.reviewed(ctx, userID) {
			return nil, newProblem(http.StatusUnprocessableEntity, "invalid_argument", "审核账号不能刷新学校缓存")
		}
		if err := s.ensureSession(ctx, userID, ""); err != nil {
			return nil, err
		}
		c, err := s.fetchOfferings(ctx, s.deps.School, userID, "", term)
		if err != nil {
			return nil, mapErr(err)
		}
		return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor(adminRefreshData{
			TermCode: term, RecordCount: c.RecordCount, ETag: c.ETag, FetchedAt: dto.FetchedAt(c.FetchedAt),
		}, c.FetchedAt, "live", false)}, nil
	})

	// POST /v1/admin/smart/offerings/{term}/import
	type adminImportBody struct {
		Records []jwc.CourseScheduleRecord `json:"records"`
	}
	type adminImportInput struct {
		RawAuthorization string `header:"Authorization" required:"false"`
		Term             string `path:"term"`
		Body             *adminImportBody
	}
	huma.Register(api, huma.Operation{
		OperationID:  "admin-smart-offerings-import",
		Summary:      "Manually import/pin the shared offerings cache for a term",
		Method:       http.MethodPost,
		Path:         "/v1/admin/smart/offerings/{term}/import",
		Tags:         []string{"admin"},
		MaxBodyBytes: 16 * 1024 * 1024,
	}, func(ctx context.Context, in *adminImportInput) (*Output[dto.Envelope], error) {
		if err := s.adminAuthz(in.RawAuthorization); err != nil {
			return nil, err
		}
		term := strings.TrimSpace(in.Term)
		if term == "" {
			return nil, newProblem(http.StatusUnprocessableEntity, "invalid_argument", "缺少学期代码 term")
		}
		if in.Body == nil || len(in.Body.Records) == 0 {
			return nil, newProblem(http.StatusUnprocessableEntity, "invalid_argument", "开课记录不能为空")
		}
		c, err := buildSmartOfferingsCache(term, in.Body.Records, s.now(), "pinned")
		if err != nil {
			return nil, mapErr(err)
		}
		if err := s.deps.Store.UpsertSmartOfferings(ctx, c); err != nil {
			return nil, mapErr(err)
		}
		return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor(adminRefreshData{
			TermCode: term, RecordCount: c.RecordCount, ETag: c.ETag, FetchedAt: dto.FetchedAt(c.FetchedAt),
		}, c.FetchedAt, "pinned", false)}, nil
	})

	// GET /v1/me/smart/bootstrap
	huma.Register(api, huma.Operation{
		OperationID: "smart-bootstrap",
		Summary:     "Smart-schedule bootstrap data",
		Method:      http.MethodGet,
		Path:        "/v1/me/smart/bootstrap",
		Tags:        []string{"smart"},
	}, func(ctx context.Context, in *AuthHeaderInput) (*Output[dto.Envelope], error) {
		claims, err := s.authenticate(ctx, in.RawAuthorization)
		if err != nil {
			return nil, err
		}
		data := smartBootstrapData{
			UserID:           claims.UserID,
			AccountMasked:    s.maskedAccount(ctx, claims.UserID),
			Terms:            []jwc.TermItem{},
			MinWebVersion:    s.deps.Cfg.WebMinVersion,
			LatestWebVersion: s.deps.Cfg.WebLatestVersion,
		}
		src, review, err := s.smartSource(ctx, claims)
		if err != nil {
			return nil, err
		}
		if review {
			return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor(data, s.now(), "live", false)}, nil
		}
		e, err := s.cache.GetOrLoad(ctx, "smart:terms:"+claims.UserID, ttlTerms, func(ctx context.Context) (any, error) {
			courseTerms, courseErr := src.CourseScheduleTerms(ctx, claims.UserID, claims.DeviceID)
			acadTerms, acadErr := src.Terms(ctx, claims.UserID, claims.DeviceID)
			merged := mergeSmartTerms(acadTerms, courseTerms)
			if len(merged) > 1 {
				return merged, nil
			}
			if classTerms, cerr := src.ClassTerms(ctx, claims.UserID, claims.DeviceID); cerr == nil && len(classTerms) > 0 {
				return mergeSmartTerms(merged, classTerms), nil
			}
			if len(merged) > 0 {
				return merged, nil
			}
			if courseErr != nil {
				return nil, courseErr
			}
			return nil, acadErr
		})
		if err != nil {
			return nil, mapErr(err)
		}
		if terms, ok := e.Value.([]jwc.TermItem); ok {
			data.Terms = terms
		}
		if data.Terms == nil {
			data.Terms = []jwc.TermItem{}
		}
		return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor(data, e.FetchedAt, e.Source, e.Stale)}, nil
	})

	// GET /v1/me/smart/plan
	huma.Register(api, huma.Operation{
		OperationID: "smart-plan",
		Summary:     "Plan completion for smart schedule",
		Method:      http.MethodGet,
		Path:        "/v1/me/smart/plan",
		Tags:        []string{"smart"},
	}, func(ctx context.Context, in *smartPlanInput) (*Output[dto.Envelope], error) {
		claims, err := s.authenticate(ctx, in.RawAuthorization)
		if err != nil {
			return nil, err
		}
		planID := strings.TrimSpace(in.PlanID)
		planKey := "own"
		var planPtr *string
		if planID != "" {
			planKey = "plan:" + planID
			planPtr = &planID
		}
		src, review, err := s.smartSource(ctx, claims)
		if err != nil {
			return nil, err
		}
		if review {
			out := map[string]any{
				"kind": "info",
				"info": map[string]any{
					"plan_name":  "示例培养方案",
					"major":      "示例专业",
					"grade":      "2026",
					"categories": []any{},
				},
			}
			return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor(out, s.now(), "live", false)}, nil
		}
		load := func(ctx context.Context) (smartPlanValue, error) {
			outcome, ferr := src.PlanCompletionForPlan(ctx, claims.UserID, claims.DeviceID, planPtr)
			if ferr == nil {
				raw, merr := json.Marshal(outcome)
				if merr == nil {
					_ = s.deps.Store.UpsertSmartPlanSnapshot(ctx, store.SmartPlanSnapshot{
						UserID: claims.UserID, PlanKey: planKey, OutcomeJSON: raw, FetchedAt: s.now(),
					})
				}
				return smartPlanValue{Data: outcome, Stale: false, Source: "live"}, nil
			}
			snap, serr := s.deps.Store.GetSmartPlanSnapshot(ctx, claims.UserID, planKey)
			if serr == nil && snap != nil && len(snap.OutcomeJSON) > 0 {
				var raw json.RawMessage = snap.OutcomeJSON
				return smartPlanValue{Data: raw, Stale: true, Source: "snapshot"}, nil
			}
			return smartPlanValue{}, ferr
		}
		key := "smart:plan:" + claims.UserID + ":" + planKey
		if wantRefresh(in.Refresh) {
			v, err := load(ctx)
			if err != nil {
				return nil, mapErr(err)
			}
			return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor(v.Data, s.now(), v.Source, v.Stale)}, nil
		}
		e, err := s.cache.GetOrLoad(ctx, key, ttlPlan, func(ctx context.Context) (any, error) {
			return load(ctx)
		})
		if err != nil {
			return nil, mapErr(err)
		}
		v, ok := e.Value.(smartPlanValue)
		if !ok {
			return nil, newProblem(http.StatusInternalServerError, "internal", "内部错误")
		}
		src0 := e.Source
		if v.Source != "" && (v.Stale || e.Source == "live") {
			src0 = v.Source
		}
		stale := e.Stale || v.Stale
		return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor(v.Data, e.FetchedAt, src0, stale)}, nil
	})

	// GET /v1/me/smart/schedule
	huma.Register(api, huma.Operation{
		OperationID: "smart-schedule",
		Summary:     "Personal schedule with snapshot fallback",
		Method:      http.MethodGet,
		Path:        "/v1/me/smart/schedule",
		Tags:        []string{"smart"},
	}, func(ctx context.Context, in *smartScheduleInput) (*Output[dto.Envelope], error) {
		claims, err := s.authenticate(ctx, in.RawAuthorization)
		if err != nil {
			return nil, err
		}
		term := strings.TrimSpace(in.Term)
		if term == "" {
			return nil, newProblem(http.StatusUnprocessableEntity, "invalid_argument", "缺少学期代码 term")
		}
		src, review, err := s.smartSource(ctx, claims)
		if err != nil {
			return nil, err
		}
		if review {
			empty := jwc.StudentScheduleResponse{DateList: []jwc.ScheduleDateInfo{}, XKXX: []json.RawMessage{}}
			return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor(empty, s.now(), "live", false)}, nil
		}
		sched, ferr := src.Timetable(ctx, claims.UserID, claims.DeviceID, term)
		if ferr == nil {
			now := s.now()
			if raw, merr := json.Marshal(sched); merr == nil {
				_ = s.deps.Store.UpsertSmartUserScheduleSnapshot(ctx, claims.UserID, term, raw, now)
			}
			return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor(sched, now, "live", false)}, nil
		}
		snap, serr := s.deps.Store.GetSmartUserSnapshot(ctx, claims.UserID, term)
		if serr == nil && snap != nil && len(snap.StudentScheduleJSON) > 0 {
			var raw json.RawMessage = snap.StudentScheduleJSON
			fetched := nowOr(snap.ScheduleFetchedAt, s.now())
			return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor(raw, fetched, "snapshot", true)}, nil
		}
		return nil, mapErr(ferr)
	})

	// GET /v1/me/smart/draft
	huma.Register(api, huma.Operation{
		OperationID: "smart-draft-get",
		Summary:     "Read the cloud-synced smart schedule draft",
		Method:      http.MethodGet,
		Path:        "/v1/me/smart/draft",
		Tags:        []string{"smart"},
	}, func(ctx context.Context, in *smartDraftGetInput) (*Output[dto.Envelope], error) {
		claims, err := s.authenticate(ctx, in.RawAuthorization)
		if err != nil {
			return nil, err
		}
		term := strings.TrimSpace(in.Term)
		if term == "" {
			return nil, newProblem(http.StatusUnprocessableEntity, "invalid_argument", "缺少学期代码 term")
		}
		if s.reviewed(ctx, claims.UserID) {
			return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor(emptyDraft(term), s.now(), "live", false)}, nil
		}
		snap, err := s.deps.Store.GetSmartUserSnapshot(ctx, claims.UserID, term)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, mapErr(err)
		}
		if errors.Is(err, store.ErrNotFound) {
			snap = nil
		}
		return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor(draftFromSnapshot(snap, term), s.now(), "live", false)}, nil
	})

	// PUT /v1/me/smart/draft
	huma.Register(api, huma.Operation{
		OperationID: "smart-draft-put",
		Summary:     "Save the smart schedule draft",
		Method:      http.MethodPut,
		Path:        "/v1/me/smart/draft",
		Tags:        []string{"smart"},
	}, func(ctx context.Context, in *smartDraftPutInput) (*Output[dto.Envelope], error) {
		claims, err := s.authenticate(ctx, in.RawAuthorization)
		if err != nil {
			return nil, err
		}
		term := strings.TrimSpace(in.Body.TermCode)
		if term == "" {
			return nil, newProblem(http.StatusUnprocessableEntity, "invalid_argument", "缺少学期代码 term_code")
		}
		if s.reviewed(ctx, claims.UserID) {
			view := smartDraftView{
				TermCode: term, PlanID: in.Body.PlanID,
				AddedKeys: nonNilStrings(in.Body.AddedKeys), RemovedKeys: nonNilStrings(in.Body.RemovedKeys),
				UsingClassCurriculum: in.Body.UsingClassCurriculum,
				ClassMeta:            normalizedClassMeta(in.Body.ClassMeta),
			}
			ts := dto.FetchedAt(s.now())
			view.UpdatedAt = &ts
			return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor(view, s.now(), "live", false)}, nil
		}
		added := nonNilStrings(in.Body.AddedKeys)
		removed := nonNilStrings(in.Body.RemovedKeys)
		addedJSON, _ := json.Marshal(added)
		removedJSON, _ := json.Marshal(removed)
		classMeta := normalizedClassMeta(in.Body.ClassMeta)
		var classMetaBytes []byte
		if string(classMeta) != "null" {
			classMetaBytes = classMeta
		}
		now := s.now()
		if err := s.deps.Store.UpsertSmartUserDraft(ctx, claims.UserID, term, in.Body.PlanID, addedJSON, removedJSON, in.Body.UsingClassCurriculum, classMetaBytes, now); err != nil {
			return nil, mapErr(err)
		}
		ts := dto.FetchedAt(now)
		view := smartDraftView{
			TermCode: term, PlanID: in.Body.PlanID,
			AddedKeys: added, RemovedKeys: removed,
			UsingClassCurriculum: in.Body.UsingClassCurriculum,
			ClassMeta:            classMeta, UpdatedAt: &ts,
		}
		return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor(view, now, "live", false)}, nil
	})

	// GET /v1/me/smart/offerings/popularity
	huma.Register(api, huma.Operation{
		OperationID: "smart-offerings-popularity",
		Summary:     "Privacy-preserving course popularity for a term",
		Method:      http.MethodGet,
		Path:        "/v1/me/smart/offerings/popularity",
		Tags:        []string{"smart"},
	}, func(ctx context.Context, in *smartPopularityInput) (*Output[dto.Envelope], error) {
		claims, err := s.authenticate(ctx, in.RawAuthorization)
		if err != nil {
			return nil, err
		}
		term := strings.TrimSpace(in.Term)
		if term == "" {
			return nil, newProblem(http.StatusUnprocessableEntity, "invalid_argument", "缺少学期代码 term")
		}
		counts := map[string]int{}
		if !s.reviewed(ctx, claims.UserID) {
			rows, err := s.deps.Store.ListSmartOfferingPopularity(ctx, term, 3)
			if err != nil {
				return nil, mapErr(err)
			}
			for _, r := range rows {
				counts[r.CourseKey] = r.Count
			}
		}
		return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor(smartPopularityData{TermCode: term, Counts: counts}, s.now(), "live", false)}, nil
	})

	// GET /v1/me/smart/class-curriculum/terms
	huma.Register(api, huma.Operation{
		OperationID: "smart-class-terms",
		Summary:     "Class curriculum terms",
		Method:      http.MethodGet,
		Path:        "/v1/me/smart/class-curriculum/terms",
		Tags:        []string{"smart"},
	}, func(ctx context.Context, in *AuthHeaderInput) (*Output[dto.Envelope], error) {
		claims, err := s.authenticate(ctx, in.RawAuthorization)
		if err != nil {
			return nil, err
		}
		src, review, err := s.smartSource(ctx, claims)
		if err != nil {
			return nil, err
		}
		if review {
			return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor([]jwc.TermItem{}, s.now(), "live", false)}, nil
		}
		e, err := s.cache.GetOrLoad(ctx, "smart:class:terms:"+claims.UserID, ttlTerms, func(ctx context.Context) (any, error) {
			terms, err := src.ClassTerms(ctx, claims.UserID, claims.DeviceID)
			if err != nil {
				return nil, err
			}
			if terms == nil {
				terms = []jwc.TermItem{}
			}
			return terms, nil
		})
		if err != nil {
			return nil, mapErr(err)
		}
		return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelope(e)}, nil
	})

	// GET /v1/me/smart/class-curriculum/departments
	huma.Register(api, huma.Operation{
		OperationID: "smart-class-departments",
		Summary:     "Class curriculum departments",
		Method:      http.MethodGet,
		Path:        "/v1/me/smart/class-curriculum/departments",
		Tags:        []string{"smart"},
	}, func(ctx context.Context, in *AuthHeaderInput) (*Output[dto.Envelope], error) {
		claims, err := s.authenticate(ctx, in.RawAuthorization)
		if err != nil {
			return nil, err
		}
		src, review, err := s.smartSource(ctx, claims)
		if err != nil {
			return nil, err
		}
		if review {
			return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor([]jwc.ClassCurriculumOption{}, s.now(), "live", false)}, nil
		}
		e, err := s.cache.GetOrLoad(ctx, "smart:class:departments", time.Hour, func(ctx context.Context) (any, error) {
			opts, err := src.ClassDepartments(ctx, claims.UserID, claims.DeviceID)
			if err != nil {
				return nil, err
			}
			if opts == nil {
				opts = []jwc.ClassCurriculumOption{}
			}
			return opts, nil
		})
		if err != nil {
			return nil, mapErr(err)
		}
		return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelope(e)}, nil
	})

	// GET /v1/me/smart/class-curriculum/subjects
	huma.Register(api, huma.Operation{
		OperationID: "smart-class-subjects",
		Summary:     "Class curriculum subjects for a department",
		Method:      http.MethodGet,
		Path:        "/v1/me/smart/class-curriculum/subjects",
		Tags:        []string{"smart"},
	}, func(ctx context.Context, in *smartClassSubjectInput) (*Output[dto.Envelope], error) {
		claims, err := s.authenticate(ctx, in.RawAuthorization)
		if err != nil {
			return nil, err
		}
		dept := strings.TrimSpace(in.Department)
		if dept == "" {
			return nil, newProblem(http.StatusUnprocessableEntity, "invalid_argument", "缺少院系代码 department")
		}
		src, review, err := s.smartSource(ctx, claims)
		if err != nil {
			return nil, err
		}
		if review {
			return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor([]jwc.ClassCurriculumOption{}, s.now(), "live", false)}, nil
		}
		e, err := s.cache.GetOrLoad(ctx, "smart:class:subjects:"+dept, time.Hour, func(ctx context.Context) (any, error) {
			opts, err := src.ClassSubjects(ctx, claims.UserID, claims.DeviceID, dept)
			if err != nil {
				return nil, err
			}
			if opts == nil {
				opts = []jwc.ClassCurriculumOption{}
			}
			return opts, nil
		})
		if err != nil {
			return nil, mapErr(err)
		}
		return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelope(e)}, nil
	})

	// GET /v1/me/smart/class-curriculum/classes
	huma.Register(api, huma.Operation{
		OperationID: "smart-class-classes",
		Summary:     "Class curriculum class options",
		Method:      http.MethodGet,
		Path:        "/v1/me/smart/class-curriculum/classes",
		Tags:        []string{"smart"},
	}, func(ctx context.Context, in *smartClassClassesInput) (*Output[dto.Envelope], error) {
		claims, err := s.authenticate(ctx, in.RawAuthorization)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.PlanCode) == "" || strings.TrimSpace(in.Department) == "" {
			return nil, newProblem(http.StatusUnprocessableEntity, "invalid_argument", "缺少 plan_code 或 department")
		}
		var subject *string
		if v := strings.TrimSpace(in.Subject); v != "" {
			subject = &v
		}
		src, review, err := s.smartSource(ctx, claims)
		if err != nil {
			return nil, err
		}
		if review {
			return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor([]jwc.ClassCurriculumClassOption{}, s.now(), "live", false)}, nil
		}
		classes, err := src.ClassClasses(ctx, claims.UserID, claims.DeviceID, in.PlanCode, in.Department, subject)
		if err != nil {
			return nil, mapErr(err)
		}
		if classes == nil {
			classes = []jwc.ClassCurriculumClassOption{}
		}
		return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor(classes, s.now(), "live", false)}, nil
	})

	// GET /v1/me/smart/class-curriculum/courses
	huma.Register(api, huma.Operation{
		OperationID: "smart-class-courses",
		Summary:     "Class curriculum courses",
		Method:      http.MethodGet,
		Path:        "/v1/me/smart/class-curriculum/courses",
		Tags:        []string{"smart"},
	}, func(ctx context.Context, in *smartClassCoursesInput) (*Output[dto.Envelope], error) {
		claims, err := s.authenticate(ctx, in.RawAuthorization)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.PlanCode) == "" || strings.TrimSpace(in.ClassCode) == "" {
			return nil, newProblem(http.StatusUnprocessableEntity, "invalid_argument", "缺少 plan_code 或 class_code")
		}
		src, review, err := s.smartSource(ctx, claims)
		if err != nil {
			return nil, err
		}
		if review {
			return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor([]jwc.CourseScheduleRecord{}, s.now(), "live", false)}, nil
		}
		courses, err := src.ClassCurriculum(ctx, claims.UserID, claims.DeviceID, in.PlanCode, in.ClassCode)
		if err != nil {
			return nil, mapErr(err)
		}
		if courses == nil {
			courses = []jwc.CourseScheduleRecord{}
		}
		return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor(courses, s.now(), "live", false)}, nil
	})
}

func envelopeFor(data any, fetched time.Time, source string, stale bool) *dto.Envelope {
	if source == "" {
		source = "live"
	}
	return &dto.Envelope{
		Data: data,
		Meta: dto.Meta{FetchedAt: dto.FetchedAt(fetched), Stale: stale, Source: source},
	}
}

func nowOr(t *time.Time, fallback time.Time) time.Time {
	if t != nil {
		return *t
	}
	return fallback
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func normalizedClassMeta(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage("null")
	}
	return raw
}

func mergeSmartTerms(primary, secondary []jwc.TermItem) []jwc.TermItem {
	seen := make(map[string]struct{}, len(primary)+len(secondary))
	out := make([]jwc.TermItem, 0, len(primary)+len(secondary))
	for _, list := range [][]jwc.TermItem{primary, secondary} {
		for _, item := range list {
			code := strings.TrimSpace(item.TermCode)
			if code == "" {
				continue
			}
			if _, ok := seen[code]; ok {
				continue
			}
			seen[code] = struct{}{}
			out = append(out, item)
		}
	}
	return out
}
