package review

import (
	"context"
	"testing"

	"github.com/Sibuxiangx/loveace-go/core/services/jwc"
)

func TestCourseQueryFixturesSupportFiltersAndPagination(t *testing.T) {
	var r Reads
	ctx := context.Background()

	terms, err := r.CourseScheduleTerms(ctx, "review", "d1")
	if err != nil || len(terms) == 0 {
		t.Fatalf("terms = %v err=%v", terms, err)
	}
	choices, err := r.CourseScheduleChoices(ctx, "review", "d1")
	if err != nil || len(choices.Departments) == 0 || len(choices.Campuses) == 0 || len(choices.Buildings) == 0 || len(choices.Categories) == 0 {
		t.Fatalf("choices incomplete: %+v err=%v", choices, err)
	}

	all, total, err := r.CourseSchedulePage(ctx, "review", "d1", jwc.CourseScheduleQuery{TermCode: terms[0].TermCode}, 1, 20)
	if err != nil || total != 4 || len(all) != 4 {
		t.Fatalf("all = %d/%d err=%v", len(all), total, err)
	}
	// Verify multi-slot course and full course exist with capacity/remaining/remark.
	var hasRemark, hasFull bool
	for _, rec := range all {
		if rec.Xkbz != nil && *rec.Xkbz != "" {
			hasRemark = true
		}
		if rec.Bkskyl != nil && *rec.Bkskyl == 0 {
			hasFull = true
		}
	}
	if !hasRemark || !hasFull {
		t.Fatalf("expected remark=%v and full=%v in review fixtures", hasRemark, hasFull)
	}

	// Keyword filter + weekday filter.
	filtered, fTotal, err := r.CourseSchedulePage(ctx, "review", "d1", jwc.CourseScheduleQuery{TermCode: terms[0].TermCode, CourseName: "高等数学", Weekday: 1}, 1, 20)
	if err != nil || fTotal != 1 || len(filtered) != 1 {
		t.Fatalf("filtered = %d/%d err=%v", len(filtered), fTotal, err)
	}

	// Pagination.
	p2, pTotal, err := r.CourseSchedulePage(ctx, "review", "d1", jwc.CourseScheduleQuery{TermCode: terms[0].TermCode}, 2, 2)
	if err != nil || pTotal != 4 || len(p2) != 2 {
		t.Fatalf("page2 = %d/%d err=%v", len(p2), pTotal, err)
	}
}
