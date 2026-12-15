package school

import (
	"context"

	"github.com/Sibuxiangx/loveace-go/core/services/jwc"
)

// CourseScheduleTerms lists the selectable course-offering terms.
func (m *Manager) CourseScheduleTerms(ctx context.Context, userID, deviceID string) ([]jwc.TermItem, error) {
	s, err := m.SessionFor(ctx, userID, deviceID)
	if err != nil {
		return nil, err
	}
	out, err := jwc.New(s).CourseScheduleTerms(ctx)
	if err != nil {
		m.markAuthFailed(userID, s, err)
	}
	return out, err
}

// CourseScheduleForTerm fetches every course offering of one term.
func (m *Manager) CourseScheduleForTerm(ctx context.Context, userID, deviceID, termCode string) ([]jwc.CourseScheduleRecord, error) {
	s, err := m.SessionFor(ctx, userID, deviceID)
	if err != nil {
		return nil, err
	}
	out, err := jwc.New(s).CourseScheduleForTerm(ctx, termCode)
	if err != nil {
		m.markAuthFailed(userID, s, err)
	}
	return out, err
}

// PlanCompletionForPlan fetches the plan-completion tree for an optional plan.
func (m *Manager) PlanCompletionForPlan(ctx context.Context, userID, deviceID string, planID *string) (*jwc.PlanCompletionOutcome, error) {
	s, err := m.SessionFor(ctx, userID, deviceID)
	if err != nil {
		return nil, err
	}
	out, err := jwc.New(s).PlanCompletion(ctx, planID)
	if err != nil {
		m.markAuthFailed(userID, s, err)
	}
	return out, err
}

// ClassTerms lists the selectable class-curriculum terms.
func (m *Manager) ClassTerms(ctx context.Context, userID, deviceID string) ([]jwc.TermItem, error) {
	s, err := m.SessionFor(ctx, userID, deviceID)
	if err != nil {
		return nil, err
	}
	out, err := jwc.New(s).ClassCurriculumTerms(ctx)
	if err != nil {
		m.markAuthFailed(userID, s, err)
	}
	return out, err
}

// ClassDepartments lists the departments available for class curriculum.
func (m *Manager) ClassDepartments(ctx context.Context, userID, deviceID string) ([]jwc.ClassCurriculumOption, error) {
	s, err := m.SessionFor(ctx, userID, deviceID)
	if err != nil {
		return nil, err
	}
	out, err := jwc.New(s).ClassCurriculumDepartments(ctx)
	if err != nil {
		m.markAuthFailed(userID, s, err)
	}
	return out, err
}

// ClassSubjects lists the subjects of one department.
func (m *Manager) ClassSubjects(ctx context.Context, userID, deviceID, departmentCode string) ([]jwc.ClassCurriculumOption, error) {
	s, err := m.SessionFor(ctx, userID, deviceID)
	if err != nil {
		return nil, err
	}
	out, err := jwc.New(s).ClassCurriculumSubjects(ctx, departmentCode)
	if err != nil {
		m.markAuthFailed(userID, s, err)
	}
	return out, err
}

// ClassClasses lists the classes matching a plan/department/subject.
func (m *Manager) ClassClasses(ctx context.Context, userID, deviceID, planCode, departmentCode string, subjectCode *string) ([]jwc.ClassCurriculumClassOption, error) {
	s, err := m.SessionFor(ctx, userID, deviceID)
	if err != nil {
		return nil, err
	}
	out, err := jwc.New(s).ClassCurriculumClasses(ctx, planCode, departmentCode, subjectCode)
	if err != nil {
		m.markAuthFailed(userID, s, err)
	}
	return out, err
}

// ClassCurriculum fetches the curriculum of one plan/class.
func (m *Manager) ClassCurriculum(ctx context.Context, userID, deviceID, planCode, classCode string) ([]jwc.CourseScheduleRecord, error) {
	s, err := m.SessionFor(ctx, userID, deviceID)
	if err != nil {
		return nil, err
	}
	out, err := jwc.New(s).ClassCurriculum(ctx, planCode, classCode)
	if err != nil {
		m.markAuthFailed(userID, s, err)
	}
	return out, err
}
