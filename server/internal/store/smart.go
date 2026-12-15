package store

import (
	"time"

	"github.com/Sibuxiangx/loveace-go/server/internal/vault"
)

// QR auth session lifecycle states.
const (
	QRSessionPending   = "pending"
	QRSessionVerifying = "verifying"
	QRSessionApproved  = "approved"
	QRSessionConsumed  = "consumed"
	QRSessionExpired   = "expired"
)

// QRAuthSession is one cross-device QR login session. Only hashes of the
// challenge and poll secret are stored; the ephemeral private key is sealed
// by the vault and wiped once the session is approved.
type QRAuthSession struct {
	ID              string
	ChallengeIDHash string
	PollSecretHash  string
	ClientName      string
	Platform        string
	SealedEphPriv   vault.Stored
	Status          string
	UserID          string
	Attempts        int
	ExpiresAt       time.Time
	CreatedAt       time.Time
}

// SmartOfferingsCache is the cached course-offering payload for one term.
type SmartOfferingsCache struct {
	TermCode             string
	PayloadGzip          []byte
	RecordCount          int
	ETag                 string
	FetchedAt            time.Time
	LastRefreshAttemptAt time.Time
	RefreshStatus        string
}

// SmartUserSnapshot is one user's smart-schedule workspace for one term.
type SmartUserSnapshot struct {
	UserID               string
	TermCode             string
	PlanID               string
	StudentScheduleJSON  []byte
	ScheduleFetchedAt    *time.Time
	AddedKeysJSON        []byte
	RemovedKeysJSON      []byte
	UsingClassCurriculum bool
	ClassMetaJSON        []byte
	DraftUpdatedAt       *time.Time
	UpdatedAt            time.Time
}

// SmartPlanSnapshot is one cached smart-schedule computation result for a
// user and plan key (e.g. "own" or "plan:"+planID).
type SmartPlanSnapshot struct {
	UserID      string
	PlanKey     string
	OutcomeJSON []byte
	FetchedAt   time.Time
}

// SmartOfferingPopularity is one aggregated added-course count.
type SmartOfferingPopularity struct {
	CourseKey string
	Count     int
}
