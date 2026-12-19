package review

import (
	"context"
	"strings"

	"github.com/Sibuxiangx/loveace-go/core/services/jwc"
)

// CourseScheduleTerms returns synthetic terms for the review account's live
// course-offering query screen.
func (Reads) CourseScheduleTerms(context.Context, string, string) ([]jwc.TermItem, error) {
	return []jwc.TermItem{
		{TermCode: "2026-2027-2-1", TermName: "2026-2027学年春季学期", IsCurrent: true},
		{TermCode: "2026-2027-1-1", TermName: "2026-2027学年秋季学期", IsCurrent: false},
	}, nil
}

// CourseScheduleChoices returns synthetic dropdown options matching the sample
// offerings below.
func (Reads) CourseScheduleChoices(context.Context, string, string) (*jwc.CourseScheduleChoices, error) {
	return &jwc.CourseScheduleChoices{
		Departments: []jwc.ClassCurriculumOption{
			{Code: "01", Name: "示例数学学院"},
			{Code: "02", Name: "示例信息学院"},
			{Code: "03", Name: "示例经管学院"},
		},
		Campuses: []jwc.ClassCurriculumOption{
			{Code: "2", Name: "示例西校区"},
			{Code: "1", Name: "示例东校区"},
		},
		Buildings: []jwc.ClassCurriculumOption{
			{Code: "B1", Name: "示例一号教学楼"},
			{Code: "B2", Name: "示例二号教学楼"},
		},
		Categories: []jwc.ClassCurriculumOption{
			{Code: "A", Name: "通识必修"},
			{Code: "B", Name: "专业必修"},
			{Code: "C", Name: "通识选修"},
		},
	}, nil
}

// CourseSchedulePage filters synthetic course offerings using the same filter
// semantics as the live JWC endpoint so reviewers can search, filter, paginate
// and inspect capacity/remaining/remarks/multi-slot details.
func (Reads) CourseSchedulePage(_ context.Context, _, _ string, q jwc.CourseScheduleQuery, pageNum, pageSize int64) ([]jwc.CourseScheduleRecord, int64, error) {
	all := sampleCourseOfferings(q.TermCode)
	var matched []jwc.CourseScheduleRecord
	for _, r := range all {
		if q.CourseName != "" && (r.Kcm == nil || !strings.Contains(strings.ToLower(*r.Kcm), strings.ToLower(q.CourseName))) {
			continue
		}
		if q.CourseCode != "" && (r.Kch == nil || !strings.Contains(strings.ToLower(*r.Kch), strings.ToLower(q.CourseCode))) {
			continue
		}
		if q.Teacher != "" && (r.Skjs == nil || !strings.Contains(strings.ToLower(*r.Skjs), strings.ToLower(q.Teacher))) {
			continue
		}
		if q.Department != "" && (r.Kkxsh == nil || *r.Kkxsh != q.Department) {
			continue
		}
		if q.Campus != "" && (r.Kkxqh == nil || *r.Kkxqh != q.Campus) {
			continue
		}
		if q.Building != "" && (r.Jxlh == nil || *r.Jxlh != q.Building) {
			continue
		}
		if q.Category != "" && (r.Kclbdm == nil || *r.Kclbdm != q.Category) {
			continue
		}
		if q.Weekday > 0 && (r.Skxq == nil || *r.Skxq != q.Weekday) {
			continue
		}
		if q.Section > 0 && (r.Skjc == nil || *r.Skjc != q.Section) {
			continue
		}
		matched = append(matched, r)
	}
	total := int64(len(matched))
	if pageNum < 1 {
		pageNum = 1
	}
	if pageSize < 1 {
		pageSize = 20
	}
	start := (pageNum - 1) * pageSize
	if start >= total {
		return []jwc.CourseScheduleRecord{}, total, nil
	}
	end := min(start+pageSize, total)
	return matched[start:end], total, nil
}

func strp(s string) *string { return &s }
func i64p(v int64) *int64   { return &v }

func sampleCourseOfferings(term string) []jwc.CourseScheduleRecord {
	if term == "" {
		term = "2026-2027-2-1"
	}
	return []jwc.CourseScheduleRecord{
		// Multi-slot course with remark and remaining seats.
		{
			ID: strp("rev-1a"), Zxjxjhh: strp(term), Kch: strp("MA1001"), Kxh: strp("01"), Kcm: strp("示例高等数学"),
			Xf: i64p(4), Xs: i64p(64), Kkxsh: strp("01"), Kkxsjc: strp("示例数学学院"),
			Kslxdm: strp("01"), Kslxmc: strp("考试"), Skjs: strp("示例张老师"),
			Bkskrl: i64p(120), Bkskyl: i64p(18), Xkmssm: strp("直选式"),
			Xkxzsm: strp("限示例西校区本科生选课"), Xkbz: strp("每周两次授课，请按两个时段共同安排时间"),
			Kkxqh: strp("2"), Kkxqm: strp("示例西校区"), Xqh: strp("2"), Xqm: strp("示例西校区"),
			Jxlh: strp("B1"), Jxlm: strp("示例一号教学楼"), Jash: strp("101"), Jasm: strp("101"),
			Skxq: i64p(1), Skjc: i64p(1), Cxjc: i64p(2), Zcsm: strp("1-16周"),
			Kclbdm: strp("A"), Kclbmc: strp("通识必修"), Mxbj: strp("示例2601、示例2602"), Xss: i64p(102),
		},
		{
			ID: strp("rev-1b"), Zxjxjhh: strp(term), Kch: strp("MA1001"), Kxh: strp("01"), Kcm: strp("示例高等数学"),
			Xf: i64p(4), Xs: i64p(64), Kkxsh: strp("01"), Kkxsjc: strp("示例数学学院"),
			Kslxdm: strp("01"), Kslxmc: strp("考试"), Skjs: strp("示例张老师"),
			Bkskrl: i64p(120), Bkskyl: i64p(18), Xkmssm: strp("直选式"),
			Xkxzsm: strp("限示例西校区本科生选课"), Xkbz: strp("每周两次授课，请按两个时段共同安排时间"),
			Kkxqh: strp("2"), Kkxqm: strp("示例西校区"), Xqh: strp("2"), Xqm: strp("示例西校区"),
			Jxlh: strp("B1"), Jxlm: strp("示例一号教学楼"), Jash: strp("101"), Jasm: strp("101"),
			Skxq: i64p(3), Skjc: i64p(3), Cxjc: i64p(2), Zcsm: strp("1-16周"),
			Kclbdm: strp("A"), Kclbmc: strp("通识必修"), Mxbj: strp("示例2601、示例2602"), Xss: i64p(102),
		},
		// Full course (bkskyl = 0) with remark.
		{
			ID: strp("rev-2"), Zxjxjhh: strp(term), Kch: strp("CS2001"), Kxh: strp("01"), Kcm: strp("示例数据结构"),
			Xf: i64p(3), Xs: i64p(48), Kkxsh: strp("02"), Kkxsjc: strp("示例信息学院"),
			Kslxdm: strp("01"), Kslxmc: strp("考试"), Skjs: strp("示例李老师"),
			Bkskrl: i64p(60), Bkskyl: i64p(0), Xkmssm: strp("抽签式"),
			Xkxzsm: strp("需先修示例程序设计"), Xkbz: strp("含上机实验，请勿与实验时段冲突"),
			Kkxqh: strp("2"), Kkxqm: strp("示例西校区"), Xqh: strp("2"), Xqm: strp("示例西校区"),
			Jxlh: strp("B2"), Jxlm: strp("示例二号教学楼"), Jash: strp("302"), Jasm: strp("302"),
			Skxq: i64p(2), Skjc: i64p(5), Cxjc: i64p(2), Zcsm: strp("1-16周"),
			Kclbdm: strp("B"), Kclbmc: strp("专业必修"), Mxbj: strp("示例计科2501"), Xss: i64p(60),
		},
		// Elective on east campus.
		{
			ID: strp("rev-3"), Zxjxjhh: strp(term), Kch: strp("EC3002"), Kxh: strp("02"), Kcm: strp("示例经济与社会"),
			Xf: i64p(2), Xs: i64p(32), Kkxsh: strp("03"), Kkxsjc: strp("示例经管学院"),
			Kslxdm: strp("02"), Kslxmc: strp("考查"), Skjs: strp("示例王老师"),
			Bkskrl: i64p(80), Bkskyl: i64p(27), Xkmssm: strp("直选式"),
			Xkxzsm: strp("全校通识选修"), Xkbz: strp("平时成绩占比 50%，建议大二以上选修"),
			Kkxqh: strp("1"), Kkxqm: strp("示例东校区"), Xqh: strp("1"), Xqm: strp("示例东校区"),
			Jxlh: strp("B1"), Jxlm: strp("示例一号教学楼"), Jash: strp("205"), Jasm: strp("205"),
			Skxq: i64p(4), Skjc: i64p(7), Cxjc: i64p(2), Zcsm: strp("1-16周"),
			Kclbdm: strp("C"), Kclbmc: strp("通识选修"), Mxbj: strp("面向全校"), Xss: i64p(53),
		},
	}
}
