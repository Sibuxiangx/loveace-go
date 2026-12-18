package api

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/Sibuxiangx/loveace-go/core/services/jwc"
	"github.com/Sibuxiangx/loveace-go/server/internal/store"
)

//go:embed seed_offerings/*.json.gz
var seedOfferingsFS embed.FS

// seedOfferingsFetchedAt records when the bundled baseline offerings snapshots
// were captured from the campus intranet endpoint.
var seedOfferingsFetchedAt = time.Date(2026, 12, 18, 12, 14, 0, 0, time.FixedZone("CST", 8*3600))

var (
	seedOfferingsMu    sync.RWMutex
	seedOfferingsCache = map[string]*store.SmartOfferingsCache{}
)

// loadEmbeddedOfferings returns a pinned baseline offerings snapshot bundled
// in the binary for term, or (nil, false) when none exists.
func loadEmbeddedOfferings(term string) (*store.SmartOfferingsCache, bool) {
	term = strings.TrimSpace(term)
	if term == "" || strings.ContainsAny(term, `/\..`) {
		return nil, false
	}

	seedOfferingsMu.RLock()
	if cached, ok := seedOfferingsCache[term]; ok {
		seedOfferingsMu.RUnlock()
		return cached, cached != nil
	}
	seedOfferingsMu.RUnlock()

	gzBytes, err := seedOfferingsFS.ReadFile("seed_offerings/" + term + ".json.gz")
	if err != nil {
		return nil, false
	}
	zr, err := gzip.NewReader(bytes.NewReader(gzBytes))
	if err != nil {
		return nil, false
	}
	raw, err := io.ReadAll(zr)
	_ = zr.Close()
	if err != nil {
		return nil, false
	}
	var recs []jwc.CourseScheduleRecord
	if err := json.Unmarshal(raw, &recs); err != nil || len(recs) == 0 {
		return nil, false
	}

	c, err := buildSmartOfferingsCache(term, recs, seedOfferingsFetchedAt, "pinned")
	if err != nil {
		return nil, false
	}

	seedOfferingsMu.Lock()
	seedOfferingsCache[term] = &c
	seedOfferingsMu.Unlock()
	return &c, true
}

func buildSmartOfferingsCache(term string, recs []jwc.CourseScheduleRecord, fetchedAt time.Time, status string) (store.SmartOfferingsCache, error) {
	raw, err := json.Marshal(recs)
	if err != nil {
		return store.SmartOfferingsCache{}, err
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		return store.SmartOfferingsCache{}, err
	}
	if err := zw.Close(); err != nil {
		return store.SmartOfferingsCache{}, err
	}
	sum := sha256.Sum256(raw)
	etag := `"off-` + hex.EncodeToString(sum[:])[:16] + `"`
	return store.SmartOfferingsCache{
		TermCode:             term,
		PayloadGzip:          buf.Bytes(),
		RecordCount:          len(recs),
		ETag:                 etag,
		FetchedAt:            fetchedAt,
		LastRefreshAttemptAt: fetchedAt,
		RefreshStatus:        status,
	}, nil
}
