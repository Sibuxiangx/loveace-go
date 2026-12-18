package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"

	"github.com/Sibuxiangx/loveace-go/core/services/jwc"
	"github.com/Sibuxiangx/loveace-go/server/internal/config"
	"github.com/Sibuxiangx/loveace-go/server/internal/store"
	"github.com/Sibuxiangx/loveace-go/server/internal/store/mem"
	"github.com/Sibuxiangx/loveace-go/server/internal/token"
)

type mockSmartReads struct {
	mu sync.Mutex

	offeringsFn   func(ctx context.Context, userID, deviceID, term string) ([]jwc.CourseScheduleRecord, error)
	timetableFn   func(ctx context.Context, userID, deviceID, term string) (*jwc.StudentScheduleResponse, error)
	planFn        func(ctx context.Context, userID, deviceID string, planID *string) (*jwc.PlanCompletionOutcome, error)
	termsFn       func(ctx context.Context, userID, deviceID string) ([]jwc.TermItem, error)
	classTermsFn  func(ctx context.Context, userID, deviceID string) ([]jwc.TermItem, error)
	courseTermsFn func(ctx context.Context, userID, deviceID string) ([]jwc.TermItem, error)

	offeringsCalls int
	timetableCalls int
	planCalls      int
}

func (m *mockSmartReads) Terms(ctx context.Context, userID, deviceID string) ([]jwc.TermItem, error) {
	m.mu.Lock()
	fn := m.termsFn
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, userID, deviceID)
	}
	return []jwc.TermItem{}, nil
}

func (m *mockSmartReads) CourseScheduleTerms(ctx context.Context, userID, deviceID string) ([]jwc.TermItem, error) {
	m.mu.Lock()
	fn := m.courseTermsFn
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, userID, deviceID)
	}
	return []jwc.TermItem{}, nil
}

func (m *mockSmartReads) CourseScheduleForTerm(ctx context.Context, userID, deviceID, termCode string) ([]jwc.CourseScheduleRecord, error) {
	m.mu.Lock()
	m.offeringsCalls++
	fn := m.offeringsFn
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, userID, deviceID, termCode)
	}
	return []jwc.CourseScheduleRecord{}, nil
}

func (m *mockSmartReads) PlanCompletionForPlan(ctx context.Context, userID, deviceID string, planID *string) (*jwc.PlanCompletionOutcome, error) {
	m.mu.Lock()
	m.planCalls++
	fn := m.planFn
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, userID, deviceID, planID)
	}
	return &jwc.PlanCompletionOutcome{Kind: jwc.OutcomeInfo, Info: &jwc.PlanCompletionInfo{PlanName: "测试方案"}}, nil
}

func (m *mockSmartReads) Timetable(ctx context.Context, userID, deviceID, termCode string) (*jwc.StudentScheduleResponse, error) {
	m.mu.Lock()
	m.timetableCalls++
	fn := m.timetableFn
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, userID, deviceID, termCode)
	}
	return &jwc.StudentScheduleResponse{AllUnits: 20, DateList: []jwc.ScheduleDateInfo{}}, nil
}

func (m *mockSmartReads) ClassTerms(ctx context.Context, userID, deviceID string) ([]jwc.TermItem, error) {
	m.mu.Lock()
	fn := m.classTermsFn
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, userID, deviceID)
	}
	return []jwc.TermItem{}, nil
}

func (m *mockSmartReads) ClassDepartments(context.Context, string, string) ([]jwc.ClassCurriculumOption, error) {
	return []jwc.ClassCurriculumOption{}, nil
}

func (m *mockSmartReads) ClassSubjects(context.Context, string, string, string) ([]jwc.ClassCurriculumOption, error) {
	return []jwc.ClassCurriculumOption{}, nil
}

func (m *mockSmartReads) ClassClasses(context.Context, string, string, string, string, *string) ([]jwc.ClassCurriculumClassOption, error) {
	return []jwc.ClassCurriculumClassOption{}, nil
}

func (m *mockSmartReads) ClassCurriculum(context.Context, string, string, string, string) ([]jwc.CourseScheduleRecord, error) {
	return []jwc.CourseScheduleRecord{}, nil
}

func (m *mockSmartReads) calls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.offeringsCalls
}

type smartTestEnv struct {
	srv     *Server
	store   *mem.Store
	handler http.Handler
	mock    *mockSmartReads
}

func newSmartTestEnv(t *testing.T, cfg config.Config) *smartTestEnv {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AccessTokenTTL = 15 * time.Minute
	cfg.RefreshTokenTTL = 30 * 24 * time.Hour
	st := mem.New()
	srv := New(Deps{
		Cfg:    cfg,
		Store:  st,
		Tokens: token.NewManager(priv, cfg.AccessTokenTTL, cfg.RefreshTokenTTL),
	})
	mock := &mockSmartReads{}
	old := smartReadsOverride
	smartReadsOverride = mock
	t.Cleanup(func() { smartReadsOverride = old })

	r := chi.NewRouter()
	r.Use(srv.webVersionMiddleware)
	api := humachi.New(r, huma.DefaultConfig("Test", "0.1.0"))
	srv.registerSmart(api)
	return &smartTestEnv{srv: srv, store: st, handler: r, mock: mock}
}

func (e *smartTestEnv) tokenFor(t *testing.T, n int) (string, string) {
	t.Helper()
	ctx := context.Background()
	u, _, err := e.store.GetOrCreateUser(ctx, "hash-"+string(rune('a'+n)))
	if err != nil {
		t.Fatal(err)
	}
	d, err := e.store.CreateDevice(ctx, u.ID, "test", "web")
	if err != nil {
		t.Fatal(err)
	}
	pair, err := e.srv.newTokenPair(ctx, u.ID, d.ID, e.srv.now())
	if err != nil {
		t.Fatal(err)
	}
	return pair.AccessToken, u.ID
}

type smartResp struct {
	status int
	header http.Header
	raw    map[string]any
}

func (e *smartTestEnv) do(t *testing.T, method, path, tok string, body any, headers map[string]string) smartResp {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	res := rec.Result()
	var raw map[string]any
	_ = json.NewDecoder(res.Body).Decode(&raw)
	return smartResp{status: res.StatusCode, header: res.Header, raw: raw}
}

func envelopeParts(t *testing.T, r smartResp) (map[string]any, map[string]any) {
	t.Helper()
	data, ok := r.raw["data"].(map[string]any)
	if !ok {
		t.Fatalf("missing data object in %v", r.raw)
	}
	meta, ok := r.raw["meta"].(map[string]any)
	if !ok {
		t.Fatalf("missing meta object in %v", r.raw)
	}
	return data, meta
}

func TestSmartOfferingsSharedCacheCooldownAndETag(t *testing.T) {
	e := newSmartTestEnv(t, config.Config{})
	tok1, _ := e.tokenFor(t, 0)
	tok2, _ := e.tokenFor(t, 1)
	e.mock.offeringsFn = func(context.Context, string, string, string) ([]jwc.CourseScheduleRecord, error) {
		name := "高等数学"
		return []jwc.CourseScheduleRecord{{Kcm: &name}}, nil
	}

	r := e.do(t, http.MethodGet, "/v1/me/smart/offerings?term=2025-2026-1", tok1, nil, nil)
	if r.status != http.StatusOK {
		t.Fatalf("status = %d body=%v", r.status, r.raw)
	}
	data, meta := envelopeParts(t, r)
	if meta["source"] != "live" || meta["stale"] != false {
		t.Fatalf("meta = %v", meta)
	}
	if data["term_code"] != "2025-2026-1" {
		t.Fatalf("data = %v", data)
	}
	recs, _ := data["records"].([]any)
	if len(recs) != 1 {
		t.Fatalf("records = %v", data["records"])
	}
	etag := r.header.Get("ETag")
	if etag == "" || r.header.Get("Cache-Control") != "private, max-age=60" {
		t.Fatalf("headers = %v", r.header)
	}
	if e.mock.calls() != 1 {
		t.Fatalf("offerings calls = %d, want 1", e.mock.calls())
	}

	// Second user shares the cache with zero upstream calls.
	r2 := e.do(t, http.MethodGet, "/v1/me/smart/offerings?term=2025-2026-1", tok2, nil, nil)
	if r2.status != http.StatusOK {
		t.Fatalf("status = %d", r2.status)
	}
	_, meta2 := envelopeParts(t, r2)
	if meta2["source"] != "cache" || meta2["stale"] != false {
		t.Fatalf("meta2 = %v", meta2)
	}
	if e.mock.calls() != 1 {
		t.Fatalf("offerings calls = %d, want 1 (shared cache)", e.mock.calls())
	}

	// If-None-Match on a fresh cache -> 304.
	r304 := e.do(t, http.MethodGet, "/v1/me/smart/offerings?term=2025-2026-1", tok2, nil, map[string]string{"If-None-Match": etag})
	if r304.status != http.StatusNotModified {
		t.Fatalf("status = %d, want 304", r304.status)
	}
	if r304.header.Get("ETag") != etag {
		t.Fatalf("304 etag = %q, want %q", r304.header.Get("ETag"), etag)
	}

	// Premature refresh within the 5-minute cooldown must not hit the school.
	r3 := e.do(t, http.MethodGet, "/v1/me/smart/offerings?term=2025-2026-1&refresh=1", tok1, nil, nil)
	if r3.status != http.StatusOK {
		t.Fatalf("status = %d", r3.status)
	}
	_, meta3 := envelopeParts(t, r3)
	if meta3["source"] != "cache" {
		t.Fatalf("meta3 = %v", meta3)
	}
	if e.mock.calls() != 1 {
		t.Fatalf("cooldown failed: calls = %d, want 1", e.mock.calls())
	}
}

func seedOfferings(t *testing.T, st *mem.Store, term string, fetchedAt time.Time) store.SmartOfferingsCache {
	t.Helper()
	recs := []jwc.CourseScheduleRecord{{}}
	raw, _ := json.Marshal(recs)
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(raw)
	_ = zw.Close()
	c := store.SmartOfferingsCache{
		TermCode: term, PayloadGzip: buf.Bytes(), RecordCount: len(recs),
		ETag: `"off-0123456789abcdef"`, FetchedAt: fetchedAt,
		LastRefreshAttemptAt: fetchedAt, RefreshStatus: "ok",
	}
	if err := st.UpsertSmartOfferings(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSmartOfferingsRefreshAndStaleFallback(t *testing.T) {
	e := newSmartTestEnv(t, config.Config{})
	tok, _ := e.tokenFor(t, 0)
	seedOfferings(t, e.store, "T-FAIL", e.srv.now().Add(-10*time.Minute))
	e.mock.offeringsFn = func(context.Context, string, string, string) ([]jwc.CourseScheduleRecord, error) {
		return nil, errors.New("school down")
	}
	r := e.do(t, http.MethodGet, "/v1/me/smart/offerings?term=T-FAIL&refresh=1", tok, nil, nil)
	if r.status != http.StatusOK {
		t.Fatalf("status = %d body=%v", r.status, r.raw)
	}
	_, meta := envelopeParts(t, r)
	if meta["stale"] != true || meta["source"] != "snapshot" {
		t.Fatalf("expected snapshot fallback, meta = %v", meta)
	}
	if e.mock.calls() != 1 {
		t.Fatalf("calls = %d, want 1", e.mock.calls())
	}

	// Stale cache without refresh flag serves immediately, stale+cache.
	e2 := newSmartTestEnv(t, config.Config{})
	tok2, _ := e2.tokenFor(t, 0)
	seedOfferings(t, e2.store, "T-STALE", e2.srv.now().Add(-25*time.Minute))
	e2.mock.offeringsFn = func(context.Context, string, string, string) ([]jwc.CourseScheduleRecord, error) {
		return nil, errors.New("school down")
	}
	r2 := e2.do(t, http.MethodGet, "/v1/me/smart/offerings?term=T-STALE", tok2, nil, nil)
	if r2.status != http.StatusOK {
		t.Fatalf("status = %d", r2.status)
	}
	_, meta2 := envelopeParts(t, r2)
	if meta2["stale"] != true || meta2["source"] != "cache" {
		t.Fatalf("expected stale cache, meta = %v", meta2)
	}
}

func TestSmartScheduleAndPlanSnapshotFallback(t *testing.T) {
	e := newSmartTestEnv(t, config.Config{})
	tok, _ := e.tokenFor(t, 0)
	sched := &jwc.StudentScheduleResponse{AllUnits: 24, DateList: []jwc.ScheduleDateInfo{}}
	e.mock.timetableFn = func(context.Context, string, string, string) (*jwc.StudentScheduleResponse, error) {
		return sched, nil
	}
	r := e.do(t, http.MethodGet, "/v1/me/smart/schedule?term=2025-2026-1", tok, nil, nil)
	if r.status != http.StatusOK {
		t.Fatalf("status = %d body=%v", r.status, r.raw)
	}
	data, meta := envelopeParts(t, r)
	if meta["source"] != "live" || data["all_units"] != float64(24) {
		t.Fatalf("data=%v meta=%v", data, meta)
	}
	// Upstream fails -> snapshot fallback.
	e.mock.timetableFn = func(context.Context, string, string, string) (*jwc.StudentScheduleResponse, error) {
		return nil, errors.New("school down")
	}
	r2 := e.do(t, http.MethodGet, "/v1/me/smart/schedule?term=2025-2026-1", tok, nil, nil)
	if r2.status != http.StatusOK {
		t.Fatalf("status = %d body=%v", r2.status, r2.raw)
	}
	data2, meta2 := envelopeParts(t, r2)
	if meta2["stale"] != true || meta2["source"] != "snapshot" {
		t.Fatalf("meta2 = %v", meta2)
	}
	if data2["all_units"] != float64(24) {
		t.Fatalf("snapshot data = %v", data2)
	}

	// Plan completion persists a snapshot and falls back on error.
	e.mock.planFn = func(context.Context, string, string, *string) (*jwc.PlanCompletionOutcome, error) {
		return &jwc.PlanCompletionOutcome{Kind: jwc.OutcomeNeedsSelection, Selection: &jwc.PlanSelectionResponse{Options: []jwc.PlanOption{{PlanID: "p2", PlanName: "方案2"}}}}, nil
	}
	rp := e.do(t, http.MethodGet, "/v1/me/smart/plan?plan_id=p2", tok, nil, nil)
	if rp.status != http.StatusOK {
		t.Fatalf("plan status = %d body=%v", rp.status, rp.raw)
	}
	pdata, _ := envelopeParts(t, rp)
	if pdata["kind"] != "needs_selection" {
		t.Fatalf("plan data = %v", pdata)
	}
	e.mock.planFn = func(context.Context, string, string, *string) (*jwc.PlanCompletionOutcome, error) {
		return nil, errors.New("school down")
	}
	rp2 := e.do(t, http.MethodGet, "/v1/me/smart/plan?plan_id=p2&refresh=1", tok, nil, nil)
	if rp2.status != http.StatusOK {
		t.Fatalf("plan fallback status = %d body=%v", rp2.status, rp2.raw)
	}
	pdata2, pmeta2 := envelopeParts(t, rp2)
	if pmeta2["stale"] != true || pmeta2["source"] != "snapshot" {
		t.Fatalf("plan fallback meta = %v", pmeta2)
	}
	if pdata2["kind"] != "needs_selection" {
		t.Fatalf("plan fallback data = %v", pdata2)
	}
}

func TestSmartDraftCloudSyncAndPopularity(t *testing.T) {
	e := newSmartTestEnv(t, config.Config{})
	term := "2025-2026-1"
	// GET before any save returns the empty draft shape.
	tok0, _ := e.tokenFor(t, 0)
	rg := e.do(t, http.MethodGet, "/v1/me/smart/draft?term="+term, tok0, nil, nil)
	if rg.status != http.StatusOK {
		t.Fatalf("status = %d body=%v", rg.status, rg.raw)
	}
	d0, _ := envelopeParts(t, rg)
	if d0["plan_id"] != "" || d0["updated_at"] != nil {
		t.Fatalf("empty draft = %v", d0)
	}
	if keys, ok := d0["added_keys"].([]any); !ok || len(keys) != 0 {
		t.Fatalf("added_keys = %v", d0["added_keys"])
	}

	// Three users add the same course; one uses class curriculum (excluded).
	common := "2025-2026-1|K1|01|1"
	rare := "2025-2026-1|K2|01|1"
	classOnly := "2025-2026-1|K3|01|1"
	toks := []string{}
	for i := 0; i < 3; i++ {
		tok, _ := e.tokenFor(t, i+1)
		toks = append(toks, tok)
	}
	for i, tok := range toks {
		usingClass := i == 2
		body := map[string]any{
			"term_code": term, "plan_id": "plan-A",
			"added_keys": []string{common}, "removed_keys": []string{},
			"using_class_curriculum": usingClass,
			"class_meta":             map[string]any{"class_code": "C1"},
		}
		if usingClass {
			body["added_keys"] = []string{common, classOnly}
		}
		rp := e.do(t, http.MethodPut, "/v1/me/smart/draft", tok, body, nil)
		if rp.status != http.StatusOK {
			t.Fatalf("put status = %d body=%v", rp.status, rp.raw)
		}
	}
	// A fourth user with a key below minCount=3.
	tok4, _ := e.tokenFor(t, 5)
	e.do(t, http.MethodPut, "/v1/me/smart/draft", tok4, map[string]any{
		"term_code": term, "plan_id": "plan-B",
		"added_keys": []string{rare}, "removed_keys": []string{}, "using_class_curriculum": false,
	}, nil)

	rg2 := e.do(t, http.MethodGet, "/v1/me/smart/draft?term="+term, toks[0], nil, nil)
	d1, _ := envelopeParts(t, rg2)
	if d1["plan_id"] != "plan-A" || d1["updated_at"] == nil {
		t.Fatalf("saved draft = %v", d1)
	}
	added, _ := d1["added_keys"].([]any)
	if len(added) != 1 || added[0] != common {
		t.Fatalf("added_keys = %v", added)
	}
	cm, _ := d1["class_meta"].(map[string]any)
	if cm == nil || cm["class_code"] != "C1" {
		t.Fatalf("class_meta = %v", d1["class_meta"])
	}

	rpop := e.do(t, http.MethodGet, "/v1/me/smart/offerings/popularity?term="+term, tok0, nil, nil)
	if rpop.status != http.StatusOK {
		t.Fatalf("popularity status = %d body=%v", rpop.status, rpop.raw)
	}
	pd, _ := envelopeParts(t, rpop)
	counts, _ := pd["counts"].(map[string]any)
	if counts[common] != float64(2) {
		// User 2 is using_class_curriculum=true so excluded; total 2 < 3 -> absent.
		if _, exists := counts[common]; exists {
			t.Fatalf("counts should exclude using_class_curriculum users, got %v", counts)
		}
	}
	if _, exists := counts[classOnly]; exists {
		t.Fatalf("class-curriculum user leaked into popularity: %v", counts)
	}
	if _, exists := counts[rare]; exists {
		t.Fatalf("below-threshold key leaked: %v", counts)
	}
	// Add a third non-class user for common so it crosses minCount=3.
	tok5, _ := e.tokenFor(t, 6)
	e.do(t, http.MethodPut, "/v1/me/smart/draft", tok5, map[string]any{
		"term_code": term, "plan_id": "plan-A",
		"added_keys": []string{common}, "removed_keys": []string{}, "using_class_curriculum": false,
	}, nil)
	rpop2 := e.do(t, http.MethodGet, "/v1/me/smart/offerings/popularity?term="+term, tok0, nil, nil)
	pd2, _ := envelopeParts(t, rpop2)
	counts2, _ := pd2["counts"].(map[string]any)
	if counts2[common] != float64(3) {
		t.Fatalf("counts2 = %v, want common=3", counts2)
	}
}

func TestWebVersionMiddleware(t *testing.T) {
	e := newSmartTestEnv(t, config.Config{WebMinVersion: "2.0.0", WebLatestVersion: "2.1.0"})
	tok, _ := e.tokenFor(t, 0)
	r := e.do(t, http.MethodGet, "/v1/me/smart/bootstrap", tok, nil, nil)
	if r.status != http.StatusOK {
		t.Fatalf("status = %d body=%v", r.status, r.raw)
	}
	if r.header.Get("X-Web-Min-Version") != "2.0.0" || r.header.Get("X-Web-Latest-Version") != "2.1.0" {
		t.Fatalf("version headers = %v", r.header)
	}
	data, _ := envelopeParts(t, r)
	if data["min_web_version"] != "2.0.0" || data["latest_web_version"] != "2.1.0" {
		t.Fatalf("bootstrap data = %v", data)
	}

	// Empty config emits no headers.
	e2 := newSmartTestEnv(t, config.Config{})
	tok2, _ := e2.tokenFor(t, 0)
	r2 := e2.do(t, http.MethodGet, "/v1/me/smart/bootstrap", tok2, nil, nil)
	if r2.header.Get("X-Web-Min-Version") != "" || r2.header.Get("X-Web-Latest-Version") != "" {
		t.Fatalf("unexpected version headers: %v", r2.header)
	}
}

func TestSmartBootstrapFallsBackToClassTerms(t *testing.T) {
	e := newSmartTestEnv(t, config.Config{})
	tok, _ := e.tokenFor(t, 0)
	e.mock.courseTermsFn = func(context.Context, string, string) ([]jwc.TermItem, error) {
		return nil, errors.New("no course schedule")
	}
	e.mock.classTermsFn = func(context.Context, string, string) ([]jwc.TermItem, error) {
		return []jwc.TermItem{{TermCode: "2025-2026-1", TermName: "2025-2026-1"}}, nil
	}
	r := e.do(t, http.MethodGet, "/v1/me/smart/bootstrap", tok, nil, nil)
	if r.status != http.StatusOK {
		t.Fatalf("status = %d body=%v", r.status, r.raw)
	}
	data, _ := envelopeParts(t, r)
	terms, _ := data["terms"].([]any)
	if len(terms) != 1 {
		t.Fatalf("terms = %v", data["terms"])
	}
}

func TestSmartBootstrapMergesUpcomingAcademicTerms(t *testing.T) {
	e := newSmartTestEnv(t, config.Config{})
	tok, _ := e.tokenFor(t, 0)
	e.mock.termsFn = func(context.Context, string, string) ([]jwc.TermItem, error) {
		return []jwc.TermItem{
			{TermCode: "2026-2027-2-1", TermName: "2026-2027学年下", IsCurrent: false},
			{TermCode: "2026-2027-1-1", TermName: "2026-2027学年上(当前)", IsCurrent: true},
		}, nil
	}
	e.mock.courseTermsFn = func(context.Context, string, string) ([]jwc.TermItem, error) {
		return []jwc.TermItem{
			{TermCode: "2026-2027-1-1", TermName: "2026-2027学年上", IsCurrent: true},
			{TermCode: "2025-2026-2-1", TermName: "2025-2026学年下", IsCurrent: false},
		}, nil
	}
	r := e.do(t, http.MethodGet, "/v1/me/smart/bootstrap", tok, nil, nil)
	if r.status != http.StatusOK {
		t.Fatalf("status = %d body=%v", r.status, r.raw)
	}
	data, _ := envelopeParts(t, r)
	terms, _ := data["terms"].([]any)
	if len(terms) != 3 {
		t.Fatalf("terms = %v", data["terms"])
	}
	first := terms[0].(map[string]any)
	if first["term_code"] != "2026-2027-2-1" {
		t.Fatalf("expected upcoming term first, got %v", first)
	}
}

func TestSmartOfferingsRejectsEmptyAndIgnoresZeroRecordCache(t *testing.T) {
	e := newSmartTestEnv(t, config.Config{})
	tok, _ := e.tokenFor(t, 0)
	// Seed a poisoned 0-record row.
	rawEmpty, _ := json.Marshal([]jwc.CourseScheduleRecord{})
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(rawEmpty)
	_ = zw.Close()
	_ = e.store.UpsertSmartOfferings(context.Background(), store.SmartOfferingsCache{
		TermCode: "T-EMPTY", PayloadGzip: buf.Bytes(), RecordCount: 0,
		ETag: `"off-empty"`, FetchedAt: e.srv.now(), LastRefreshAttemptAt: e.srv.now(), RefreshStatus: "ok",
	})

	// Empty upstream result must NOT cache 0 records and must return an error.
	e.mock.offeringsFn = func(context.Context, string, string, string) ([]jwc.CourseScheduleRecord, error) {
		return []jwc.CourseScheduleRecord{}, nil
	}
	rErr := e.do(t, http.MethodGet, "/v1/me/smart/offerings?term=T-EMPTY", tok, nil, nil)
	if rErr.status == http.StatusOK {
		t.Fatalf("expected error on empty offerings, got 200 body=%v", rErr.raw)
	}

	// Next valid fetch must succeed and overwrite the poisoned row.
	name := "宏观经济学"
	e.mock.offeringsFn = func(context.Context, string, string, string) ([]jwc.CourseScheduleRecord, error) {
		return []jwc.CourseScheduleRecord{{Kcm: &name}}, nil
	}
	rOK := e.do(t, http.MethodGet, "/v1/me/smart/offerings?term=T-EMPTY", tok, nil, nil)
	if rOK.status != http.StatusOK {
		t.Fatalf("status = %d body=%v", rOK.status, rOK.raw)
	}
	data, _ := envelopeParts(t, rOK)
	recs, _ := data["records"].([]any)
	if len(recs) != 1 {
		t.Fatalf("records = %v", recs)
	}
}

func TestSmartOfferingsManualOnlyPinnedAndAdminImport(t *testing.T) {
	e := newSmartTestEnv(t, config.Config{
		SmartOfferingsManualOnly: true,
		AdminToken:               "secret-admin",
	})
	tok, _ := e.tokenFor(t, 0)
	e.mock.offeringsFn = func(context.Context, string, string, string) ([]jwc.CourseScheduleRecord, error) {
		t.Fatal("user request must not call upstream in manual-only mode")
		return nil, nil
	}

	// Serves embedded pinned baseline for 2026-2027-2-1 with zero upstream calls.
	r := e.do(t, http.MethodGet, "/v1/me/smart/offerings?term=2026-2027-2-1&refresh=1", tok, nil, nil)
	if r.status != http.StatusOK {
		t.Fatalf("status = %d body=%v", r.status, r.raw)
	}
	data, meta := envelopeParts(t, r)
	if meta["source"] != "pinned" || meta["stale"] != true {
		t.Fatalf("meta = %v", meta)
	}
	if data["manual_only"] != true || data["capacity_may_be_stale"] != true {
		t.Fatalf("expected manual_only & capacity_may_be_stale, got %v %v", data["manual_only"], data["capacity_may_be_stale"])
	}
	recs, _ := data["records"].([]any)
	if len(recs) != 4125 {
		t.Fatalf("records = %d, want 4125", len(recs))
	}
	etag := r.header.Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag")
	}

	// If-None-Match returns 304 even with refresh=1 when manual-only is active.
	r304 := e.do(t, http.MethodGet, "/v1/me/smart/offerings?term=2026-2027-2-1&refresh=1", tok, nil, map[string]string{"If-None-Match": etag})
	if r304.status != http.StatusNotModified {
		t.Fatalf("status = %d, want 304", r304.status)
	}
	if e.mock.calls() != 0 {
		t.Fatalf("upstream calls = %d, want 0", e.mock.calls())
	}

	// Admin import overwrites term cache and subsequent user reads serve the imported data.
	name := "手动导入测试课"
	rImp := e.do(t, http.MethodPost, "/v1/admin/smart/offerings/2026-2027-2-1/import", "secret-admin", map[string]any{
		"records": []jwc.CourseScheduleRecord{{Kcm: &name}},
	}, nil)
	if rImp.status != http.StatusOK {
		t.Fatalf("import status = %d body=%v", rImp.status, rImp.raw)
	}

	rAfter := e.do(t, http.MethodGet, "/v1/me/smart/offerings?term=2026-2027-2-1", tok, nil, nil)
	if rAfter.status != http.StatusOK {
		t.Fatalf("status = %d body=%v", rAfter.status, rAfter.raw)
	}
	dataAfter, _ := envelopeParts(t, rAfter)
	recsAfter, _ := dataAfter["records"].([]any)
	if len(recsAfter) != 1 {
		t.Fatalf("records after import = %d, want 1", len(recsAfter))
	}
}
