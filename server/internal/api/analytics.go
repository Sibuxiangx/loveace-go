package api

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Sibuxiangx/loveace-go/server/internal/analytics"
	"github.com/Sibuxiangx/loveace-go/server/internal/vault"
)

// emitAnalytics forwards miniprogram/web events to the optional internal
// analytics-server reporter. Review accounts and unsupported platforms are
// skipped unconditionally.
func (s *Server) emitAnalytics(ctx context.Context, userID, deviceID, platform, account, eventName, reason string, at time.Time) {
	if s.deps.Analytics == nil || !analytics.AllowedPlatform(platform) {
		return
	}
	if userID != "" && s.reviewed(ctx, userID) {
		return
	}
	if account == "" && userID != "" {
		if cred, err := s.deps.Store.GetCredential(ctx, userID); err == nil {
			if plain, derr := s.deps.Vault.Decrypt(userID, cred.Blob); derr == nil {
				var p vault.CredPayload
				if json.Unmarshal(plain, &p) == nil {
					account = p.Account
				}
			}
		}
	}
	if deviceID == "" && userID != "" {
		deviceID = "user:" + userID
	}
	s.deps.Analytics.Emit(analytics.Event{
		DeviceID: deviceID,
		Platform: platform,
		Account:  account,
		Name:     eventName,
		Reason:   reason,
		At:       at,
	})
}

func (s *Server) emitAnalyticsForDevice(ctx context.Context, userID, deviceID, account, eventName, reason string, at time.Time) {
	if s.deps.Analytics == nil || userID == "" {
		return
	}
	if s.reviewed(ctx, userID) {
		return
	}
	if deviceID == "" {
		return
	}
	devs, err := s.deps.Store.ListDevices(ctx, userID)
	if err != nil {
		return
	}
	for _, d := range devs {
		if d.ID == deviceID {
			s.emitAnalytics(ctx, userID, deviceID, d.Platform, account, eventName, reason, at)
			return
		}
	}
}
