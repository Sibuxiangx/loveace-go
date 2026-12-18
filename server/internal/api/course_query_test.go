package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"

	"github.com/Sibuxiangx/loveace-go/core/services/jwc"
)

type mockCourseQueryReads struct {
	termsFn   func(context.Context, string, string) ([]jwc.TermItem, error)
	choicesFn func(context.Context, string, string) (*jwc.CourseScheduleChoices, error)
	pageFn    func(context.Context, string, string, jwc.CourseScheduleQuery, int64, int64) ([]jwc.CourseScheduleRecord, int64, error)

	lastQuery    jwc.CourseScheduleQuery
	lastPage     int64
	lastPageSize int64
	pageCalls    int
}

func (m *mockCourseQueryReads) CourseScheduleTerms(ctx context.Context, userID, deviceID string) ([]jwc.TermItem, error) {
	if m.termsFn != nil {
		return m.termsFn(ctx, userID, deviceID)
	}
	return []jwc.TermItem{{TermCode: "2026-2027-2-1", TermName: "2026-2027 春季"}}, nil
}

func (m *mockCourseQueryReads) CourseScheduleChoices(ctx context.Context, userID, deviceID string) (*jwc.CourseScheduleChoices, error) {
	if m.choicesFn != nil {
		return m.choicesFn(ctx, userID, deviceID)
	}
	return &jwc.CourseScheduleChoices{
		Departments: []jwc.ClassCurriculumOption{{Code: "01", Name: "计算机学院"}},
		Campuses:    []jwc.ClassCurriculumOption{{Code: "2", Name: "龙湖西校区"}},
		Buildings:   []jwc.ClassCurriculumOption{{Code: "36", Name: "通慧楼"}},
		Categories:  []jwc.ClassCurriculumOption{{Code: "A", Name: "专业必修"}},
	}, nil
}

func (m *mockCourseQueryReads) CourseSchedulePage(ctx context.Context, userID, deviceID string, q jwc.CourseScheduleQuery, pageNum, pageSize int64) ([]jwc.CourseScheduleRecord, int64, error) {
	m.pageCalls++
	m.lastQuery = q
	m.lastPage = pageNum
	m.lastPageSize = pageSize
	if m.pageFn != nil {
		return m.pageFn(ctx, userID, deviceID, q, pageNum, pageSize)
	}
	name, kch, kxh, xkbz := "高等数学", "MA101", "01", "仅限本科生"
	capN, remN := int64(60), int64(15)
	return []jwc.CourseScheduleRecord{
		{Kcm: &name, Kch: &kch, Kxh: &kxh, Bkskrl: &capN, Bkskyl: &remN, Xkbz: &xkbz},
	}, 42, nil
}

func TestLiveCourseQueryMetaAndSearch(t *testing.T) {
	srv, _ := newGroupTestServer(t, successTransport(t), "")
	mock := &mockCourseQueryReads{}
	courseQueryReadsOverride = mock
	t.Cleanup(func() { courseQueryReadsOverride = nil })

	r := chi.NewRouter()
	api := humachi.New(r, huma.DefaultConfig("LoveACE test", "0.1.0"))
	srv.registerCourseQuery(api)

	ctx := t.Context()
	u, _, err := srv.deps.Store.GetOrCreateUser(ctx, "user-hash-cq")
	if err != nil {
		t.Fatalf("user: %v", err)
	}
	dev, err := srv.deps.Store.CreateDevice(ctx, u.ID, "mp", "miniprogram")
	if err != nil {
		t.Fatalf("device: %v", err)
	}
	pair, err := srv.newTokenPair(ctx, u.ID, dev.ID, srv.now())
	if err != nil {
		t.Fatalf("token: %v", err)
	}

	// Unauthenticated fails 401.
	res, _ := doJSON(t, r, http.MethodGet, "/v1/me/academic/courses/meta", "", nil)
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("meta unauth = %d, want 401", res.StatusCode)
	}

	// Meta returns live terms and all four choice lists.
	res, raw := doJSON(t, r, http.MethodGet, "/v1/me/academic/courses/meta", pair.AccessToken, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("meta status = %d body=%v", res.StatusCode, raw)
	}
	env := asMap(t, raw)
	meta := env["meta"].(map[string]any)
	if meta["source"] != "live" || meta["stale"] != false {
		t.Fatalf("meta source/stale = %v", meta)
	}
	data := env["data"].(map[string]any)
	if len(data["terms"].([]any)) != 1 {
		t.Fatalf("terms = %v", data["terms"])
	}
	choices := data["choices"].(map[string]any)
	if len(choices["departments"].([]any)) != 1 || len(choices["buildings"].([]any)) != 1 {
		t.Fatalf("choices = %v", choices)
	}

	// Search forwards every filter live with no caching.
	path := "/v1/me/academic/courses/search?term=2026-2027-2-1&course_name=高数&course_code=MA&teacher=张&department=01&campus=2&building=36&category=A&weekday=2&section=1&page=2&page_size=20"
	res, raw = doJSON(t, r, http.MethodGet, path, pair.AccessToken, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("search status = %d body=%v", res.StatusCode, raw)
	}
	if mock.pageCalls != 1 || mock.lastPage != 2 || mock.lastPageSize != 20 {
		t.Fatalf("page calls/args = %d %d %d", mock.pageCalls, mock.lastPage, mock.lastPageSize)
	}
	q := mock.lastQuery
	if q.TermCode != "2026-2027-2-1" || q.CourseName != "高数" || q.CourseCode != "MA" || q.Teacher != "张" ||
		q.Department != "01" || q.Campus != "2" || q.Building != "36" || q.Category != "A" ||
		q.Weekday != 2 || q.Section != 1 {
		t.Fatalf("forwarded query mismatch: %+v", q)
	}
	sEnv := asMap(t, raw)
	sMeta := sEnv["meta"].(map[string]any)
	if sMeta["source"] != "live" || sMeta["stale"] != false {
		t.Fatalf("search meta = %v", sMeta)
	}
	sData := sEnv["data"].(map[string]any)
	if sData["total"] != float64(42) || sData["has_more"] != true {
		t.Fatalf("search total/has_more = %v/%v", sData["total"], sData["has_more"])
	}
	items := sData["items"].([]any)
	first := items[0].(map[string]any)
	if first["bkskrl"] != float64(60) || first["bkskyl"] != float64(15) || first["xkbz"] != "仅限本科生" {
		t.Fatalf("expected capacity/remaining/remark, got %v", first)
	}

	// Second call hits JWC again (no cache).
	_, _ = doJSON(t, r, http.MethodGet, path, pair.AccessToken, nil)
	if mock.pageCalls != 2 {
		t.Fatalf("expected live uncached call, got %d calls", mock.pageCalls)
	}

	// Missing term or invalid section returns 422.
	res, _ = doJSON(t, r, http.MethodGet, "/v1/me/academic/courses/search", pair.AccessToken, nil)
	if res.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("missing term = %d, want 422", res.StatusCode)
	}
	res, _ = doJSON(t, r, http.MethodGet, "/v1/me/academic/courses/search?term=2026-2027-2-1&section=11", pair.AccessToken, nil)
	if res.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("invalid section = %d, want 422", res.StatusCode)
	}
}
