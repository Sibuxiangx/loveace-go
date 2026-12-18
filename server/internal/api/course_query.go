package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Sibuxiangx/loveace-go/core/services/jwc"
	"github.com/Sibuxiangx/loveace-go/server/internal/dto"
	"github.com/Sibuxiangx/loveace-go/server/internal/token"
)

// Live course-offering query surface (no server-side cache): mirrors the
// native Android 开课查询 screen by reading terms, drop-down choices and
// paginated search results directly from JWC.

type courseQueryReads interface {
	CourseScheduleTerms(ctx context.Context, userID, deviceID string) ([]jwc.TermItem, error)
	CourseScheduleChoices(ctx context.Context, userID, deviceID string) (*jwc.CourseScheduleChoices, error)
	CourseSchedulePage(ctx context.Context, userID, deviceID string, q jwc.CourseScheduleQuery, pageNum, pageSize int64) ([]jwc.CourseScheduleRecord, int64, error)
}

var courseQueryReadsOverride courseQueryReads

func (s *Server) courseQuerySource(ctx context.Context, claims token.AccessClaims) (courseQueryReads, bool, error) {
	if courseQueryReadsOverride != nil {
		return courseQueryReadsOverride, false, nil
	}
	if s.reviewed(ctx, claims.UserID) {
		return nil, true, nil
	}
	if err := s.ensureSession(ctx, claims.UserID, claims.DeviceID); err != nil {
		return nil, false, err
	}
	return s.deps.School, false, nil
}

type courseQueryChoicesData struct {
	Departments []jwc.ClassCurriculumOption `json:"departments"`
	Campuses    []jwc.ClassCurriculumOption `json:"campuses"`
	Buildings   []jwc.ClassCurriculumOption `json:"buildings"`
	Categories  []jwc.ClassCurriculumOption `json:"categories"`
}

type courseQueryMetaData struct {
	Terms   []jwc.TermItem         `json:"terms"`
	Choices courseQueryChoicesData `json:"choices"`
}

type courseQuerySearchInput struct {
	RawAuthorization string `header:"Authorization" required:"false"`
	Term             string `query:"term" required:"false"`
	CourseName       string `query:"course_name" required:"false"`
	CourseCode       string `query:"course_code" required:"false"`
	Teacher          string `query:"teacher" required:"false"`
	Department       string `query:"department" required:"false"`
	Campus           string `query:"campus" required:"false"`
	Building         string `query:"building" required:"false"`
	Category         string `query:"category" required:"false"`
	Weekday          string `query:"weekday" required:"false"`
	Section          string `query:"section" required:"false"`
	Page             string `query:"page" required:"false"`
	PageSize         string `query:"page_size" required:"false"`
}

type courseQuerySearchData struct {
	TermCode string                     `json:"term_code"`
	Total    int64                      `json:"total"`
	Page     int64                      `json:"page"`
	PageSize int64                      `json:"page_size"`
	HasMore  bool                       `json:"has_more"`
	Items    []jwc.CourseScheduleRecord `json:"items"`
}

func emptyCourseChoices() courseQueryChoicesData {
	return courseQueryChoicesData{
		Departments: []jwc.ClassCurriculumOption{},
		Campuses:    []jwc.ClassCurriculumOption{},
		Buildings:   []jwc.ClassCurriculumOption{},
		Categories:  []jwc.ClassCurriculumOption{},
	}
}

func (s *Server) registerCourseQuery(api huma.API) {
	// GET /v1/me/academic/courses/meta (live, uncached)
	huma.Register(api, huma.Operation{
		OperationID: "course-query-meta",
		Summary:     "Live course-offering query terms and filter choices",
		Method:      http.MethodGet,
		Path:        "/v1/me/academic/courses/meta",
		Tags:        []string{"academic"},
	}, func(ctx context.Context, in *AuthHeaderInput) (*Output[dto.Envelope], error) {
		claims, err := s.authenticate(ctx, in.RawAuthorization)
		if err != nil {
			return nil, err
		}
		src, review, err := s.courseQuerySource(ctx, claims)
		if err != nil {
			return nil, err
		}
		now := s.now()
		if review {
			data := courseQueryMetaData{
				Terms:   []jwc.TermItem{},
				Choices: emptyCourseChoices(),
			}
			return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor(data, now, "live", false)}, nil
		}
		terms, err := src.CourseScheduleTerms(ctx, claims.UserID, claims.DeviceID)
		if err != nil {
			return nil, mapErr(err)
		}
		if terms == nil {
			terms = []jwc.TermItem{}
		}
		choices := emptyCourseChoices()
		if raw, cerr := src.CourseScheduleChoices(ctx, claims.UserID, claims.DeviceID); cerr == nil && raw != nil {
			if raw.Departments != nil {
				choices.Departments = raw.Departments
			}
			if raw.Campuses != nil {
				choices.Campuses = raw.Campuses
			}
			if raw.Buildings != nil {
				choices.Buildings = raw.Buildings
			}
			if raw.Categories != nil {
				choices.Categories = raw.Categories
			}
		}
		data := courseQueryMetaData{
			Terms:   terms,
			Choices: choices,
		}
		return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor(data, now, "live", false)}, nil
	})

	// GET /v1/me/academic/courses/search (live, uncached)
	huma.Register(api, huma.Operation{
		OperationID: "course-query-search",
		Summary:     "Live paginated course-offering search from JWC",
		Method:      http.MethodGet,
		Path:        "/v1/me/academic/courses/search",
		Tags:        []string{"academic"},
	}, func(ctx context.Context, in *courseQuerySearchInput) (*Output[dto.Envelope], error) {
		claims, err := s.authenticate(ctx, in.RawAuthorization)
		if err != nil {
			return nil, err
		}
		term := strings.TrimSpace(in.Term)
		if term == "" {
			return nil, newProblem(http.StatusUnprocessableEntity, "invalid_argument", "缺少学期代码 term")
		}
		parseOptInt64 := func(raw string, lo, hi int64, name string) (int64, error) {
			raw = strings.TrimSpace(raw)
			if raw == "" {
				return 0, nil
			}
			v, perr := strconv.ParseInt(raw, 10, 64)
			if perr != nil || v < lo || v > hi {
				return 0, newProblem(http.StatusUnprocessableEntity, "invalid_argument", name+" 参数无效")
			}
			return v, nil
		}
		weekday, err := parseOptInt64(in.Weekday, 0, 7, "weekday")
		if err != nil {
			return nil, err
		}
		section, err := parseOptInt64(in.Section, 0, 10, "section")
		if err != nil {
			return nil, err
		}
		page := int64(1)
		if raw := strings.TrimSpace(in.Page); raw != "" {
			v, perr := strconv.ParseInt(raw, 10, 64)
			if perr != nil || v < 1 {
				return nil, newProblem(http.StatusUnprocessableEntity, "invalid_argument", "page 参数无效")
			}
			page = v
		}
		pageSize := int64(20)
		if raw := strings.TrimSpace(in.PageSize); raw != "" {
			v, perr := strconv.ParseInt(raw, 10, 64)
			if perr != nil || v < 1 {
				return nil, newProblem(http.StatusUnprocessableEntity, "invalid_argument", "page_size 参数无效")
			}
			if v > 50 {
				v = 50
			}
			pageSize = v
		}

		src, review, err := s.courseQuerySource(ctx, claims)
		if err != nil {
			return nil, err
		}
		now := s.now()
		if review {
			data := courseQuerySearchData{
				TermCode: term,
				Total:    0,
				Page:     page,
				PageSize: pageSize,
				HasMore:  false,
				Items:    []jwc.CourseScheduleRecord{},
			}
			return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor(data, now, "live", false)}, nil
		}

		q := jwc.CourseScheduleQuery{
			TermCode:   term,
			CourseName: strings.TrimSpace(in.CourseName),
			CourseCode: strings.TrimSpace(in.CourseCode),
			Teacher:    strings.TrimSpace(in.Teacher),
			Department: strings.TrimSpace(in.Department),
			Campus:     strings.TrimSpace(in.Campus),
			Building:   strings.TrimSpace(in.Building),
			Category:   strings.TrimSpace(in.Category),
			Weekday:    weekday,
			Section:    section,
		}
		items, total, err := src.CourseSchedulePage(ctx, claims.UserID, claims.DeviceID, q, page, pageSize)
		if err != nil {
			return nil, mapErr(err)
		}
		if items == nil {
			items = []jwc.CourseScheduleRecord{}
		}
		data := courseQuerySearchData{
			TermCode: term,
			Total:    total,
			Page:     page,
			PageSize: pageSize,
			HasMore:  page*pageSize < total,
			Items:    items,
		}
		return &Output[dto.Envelope]{Status: http.StatusOK, Body: *envelopeFor(data, now, "live", false)}, nil
	})
}
