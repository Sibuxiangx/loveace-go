// Command backfill-analytics performs a one-shot, idempotent historical
// backfill of miniprogram and web login events from loveace-go's PostgreSQL
// database into analytics-server's PostgreSQL database.
//
// Student account numbers are decrypted strictly in memory to compute the same
// cross-platform student_hash (MD5(account + salt)) and 4-digit grade_prefix
// used by Android/iOS/Desktop clients. No plaintext account or password is
// ever printed or written.
package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Sibuxiangx/loveace-go/server/internal/analytics"
	"github.com/Sibuxiangx/loveace-go/server/internal/vault"
)

const backfillAppVersion = "go-backfill"

func main() {
	dryRun := flag.Bool("dry-run", false, "print counts without writing to analytics DB")
	cutoffStr := flag.String("cutoff", "", "exclusive RFC3339 upper bound for audit_log.at (defaults to now)")
	flag.Parse()

	if err := run(*dryRun, *cutoffStr); err != nil {
		fmt.Fprintln(os.Stderr, "backfill-analytics:", err)
		os.Exit(1)
	}
}

func run(dryRun bool, cutoffStr string) error {
	srcURL := strings.TrimSpace(os.Getenv("LOVEACED_DATABASE_URL"))
	dstURL := strings.TrimSpace(os.Getenv("ANALYTICS_DATABASE_URL"))
	kekHex := strings.TrimSpace(os.Getenv("LOVEACED_KEK_HEX"))
	kekVer := strings.TrimSpace(os.Getenv("LOVEACED_KEK_VERSION"))
	if kekVer == "" {
		kekVer = "v1"
	}
	hashSalt := strings.TrimSpace(os.Getenv("LOVEACED_ANALYTICS_HASH_SALT"))
	reviewAcct := strings.TrimSpace(os.Getenv("LOVEACED_REVIEW_ACCOUNT"))

	if srcURL == "" || kekHex == "" || hashSalt == "" {
		return fmt.Errorf("LOVEACED_DATABASE_URL, LOVEACED_KEK_HEX, and LOVEACED_ANALYTICS_HASH_SALT are required")
	}
	if !dryRun && dstURL == "" {
		return fmt.Errorf("ANALYTICS_DATABASE_URL is required when not using --dry-run")
	}
	kek, err := hex.DecodeString(kekHex)
	if err != nil {
		return fmt.Errorf("LOVEACED_KEK_HEX is not valid hex: %w", err)
	}
	v, err := vault.New(kek, kekVer)
	if err != nil {
		return fmt.Errorf("vault init: %w", err)
	}

	cutoff := time.Now().UTC()
	if cutoffStr != "" {
		parsed, err := time.Parse(time.RFC3339, cutoffStr)
		if err != nil {
			return fmt.Errorf("invalid --cutoff: %w", err)
		}
		cutoff = parsed.UTC()
	}

	ctx := context.Background()
	srcPool, err := pgxpool.New(ctx, srcURL)
	if err != nil {
		return fmt.Errorf("connect loveace DB: %w", err)
	}
	defer srcPool.Close()

	// Load & decrypt account -> (student_hash, grade_prefix) in memory only.
	type userMeta struct {
		hash   string
		grade  string
		review bool
	}
	users := map[string]userMeta{}
	cRows, err := srcPool.Query(ctx, `SELECT user_id::text, password_blob FROM credentials`)
	if err != nil {
		return fmt.Errorf("query credentials: %w", err)
	}
	for cRows.Next() {
		var uid string
		var blob []byte
		if err := cRows.Scan(&uid, &blob); err != nil {
			cRows.Close()
			return err
		}
		var stored vault.Stored
		if err := json.Unmarshal(blob, &stored); err != nil {
			continue
		}
		plain, err := v.Decrypt(uid, stored)
		if err != nil {
			continue
		}
		var payload vault.CredPayload
		if err := json.Unmarshal(plain, &payload); err != nil {
			continue
		}
		acct := strings.TrimSpace(payload.Account)
		if acct == "" {
			continue
		}
		if reviewAcct != "" && acct == reviewAcct {
			users[uid] = userMeta{review: true}
			continue
		}
		users[uid] = userMeta{
			hash:  analytics.StudentHash(acct, hashSalt),
			grade: analytics.GradePrefix(acct),
		}
	}
	cRows.Close()
	if err := cRows.Err(); err != nil {
		return err
	}

	// Query device-attributed login events strictly for miniprogram & web before cutoff.
	aRows, err := srcPool.Query(ctx, `
		SELECT a.at, a.user_id::text, a.device_id::text, LOWER(TRIM(d.platform)), a.event
		FROM audit_log a
		JOIN devices d ON d.id = a.device_id
		WHERE a.at < $1
		  AND a.event IN ('login.success', 'login.device_grant', 'login.shared')
		  AND LOWER(TRIM(d.platform)) IN ('miniprogram', 'web')
		ORDER BY a.at ASC
	`, cutoff)
	if err != nil {
		return fmt.Errorf("query audit_log: %w", err)
	}

	type outRow struct {
		clientID    string
		platform    string
		gradePrefix *string
		studentHash *string
		eventName   string
		eventTime   string
		createdAt   string
	}
	var toInsert []outRow
	countsByPlat := map[string]int{}
	uniqueByPlat := map[string]map[string]struct{}{
		"miniprogram": {},
		"web":         {},
	}
	allUnique := map[string]struct{}{}
	skippedNoCred := 0
	skippedReview := 0

	for aRows.Next() {
		var at time.Time
		var uid, did, plat, ev string
		if err := aRows.Scan(&at, &uid, &did, &plat, &ev); err != nil {
			aRows.Close()
			return err
		}
		um, ok := users[uid]
		if !ok {
			skippedNoCred++
			continue
		}
		if um.review {
			skippedReview++
			continue
		}
		sh := um.hash
		var gp *string
		if um.grade != "" {
			g := um.grade
			gp = &g
		}
		atUTC := at.UTC()
		toInsert = append(toInsert, outRow{
			clientID:    "go-dev:" + did,
			platform:    plat,
			gradePrefix: gp,
			studentHash: &sh,
			eventName:   "login_success",
			eventTime:   atUTC.Format("2006-01-02T15:04:05.000Z"),
			// Match analytics-server rollup bucketing (shanghaiBuckets reads created_at).
			createdAt: atUTC.Format("2006-01-02 15:04:05"),
		})
		countsByPlat[plat]++
		uniqueByPlat[plat][sh] = struct{}{}
		allUnique[sh] = struct{}{}
	}
	aRows.Close()
	if err := aRows.Err(); err != nil {
		return err
	}

	fmt.Printf("Prepared %d events (cutoff=%s)\n", len(toInsert), cutoff.Format(time.RFC3339))
	fmt.Printf("  miniprogram: %d events, %d unique users\n", countsByPlat["miniprogram"], len(uniqueByPlat["miniprogram"]))
	fmt.Printf("  web:         %d events, %d unique users\n", countsByPlat["web"], len(uniqueByPlat["web"]))
	fmt.Printf("  combined unique users: %d (skipped no-cred=%d, review=%d)\n", len(allUnique), skippedNoCred, skippedReview)

	if dryRun {
		return nil
	}

	dstPool, err := pgxpool.New(ctx, dstURL)
	if err != nil {
		return fmt.Errorf("connect analytics DB: %w", err)
	}
	defer dstPool.Close()

	var existing int64
	if err := dstPool.QueryRow(ctx, `SELECT count(*) FROM analytics_events WHERE app_version = $1`, backfillAppVersion).Scan(&existing); err != nil {
		return fmt.Errorf("check existing backfill: %w", err)
	}
	if existing > 0 {
		return fmt.Errorf("aborting: found %d existing rows with app_version=%q (already backfilled)", existing, backfillAppVersion)
	}

	const batchSize = 500
	for start := 0; start < len(toInsert); start += batchSize {
		end := min(start+batchSize, len(toInsert))
		b := &pgx.Batch{}
		for _, r := range toInsert[start:end] {
			b.Queue(`
				INSERT INTO analytics_events (
					client_id, platform, app_version,
					grade_prefix, student_hash, event_name, event_time, properties, created_at
				) VALUES ($1,$2,$3,$4,$5,$6,$7,'{}',$8)
			`, r.clientID, r.platform, backfillAppVersion, r.gradePrefix, r.studentHash, r.eventName, r.eventTime, r.createdAt)
		}
		br := dstPool.SendBatch(ctx, b)
		for range toInsert[start:end] {
			if _, err := br.Exec(); err != nil {
				br.Close()
				return fmt.Errorf("insert batch: %w", err)
			}
		}
		br.Close()
	}
	fmt.Printf("Inserted %d backfill events into analytics_events (app_version=%s)\n", len(toInsert), backfillAppVersion)
	return nil
}
