package controller

import (
	"fmt"
	"time"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

const (
	AnnotationRenewedAt    = "klados.io/renewed-at"
	AnnotationLastActiveAt = "klados.io/last-active-at"
)

// LatestActivityTime returns the most recent activity timestamp from CreationTimestamp,
// Status.LastDeployedAt, Status.LastActiveAt, klados.io/renewed-at, and klados.io/last-active-at.
func LatestActivityTime(preview *previewv1alpha1.PreviewEnvironment, now time.Time) time.Time {
	baseTime := preview.CreationTimestamp.Time
	if preview.Status.LastDeployedAt != nil && preview.Status.LastDeployedAt.Time.After(baseTime) {
		baseTime = preview.Status.LastDeployedAt.Time
	}
	if preview.Status.LastActiveAt != nil && preview.Status.LastActiveAt.Time.After(baseTime) {
		baseTime = preview.Status.LastActiveAt.Time
	}
	if preview.Annotations != nil {
		for _, ann := range []string{AnnotationRenewedAt, AnnotationLastActiveAt} {
			if raw := preview.Annotations[ann]; raw != "" {
				if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
					// Clamp caller-writable activity annotations to now so future timestamps
					// cannot bypass maxTtl or idleSleepAfter.
					if parsed.After(now) {
						parsed = now
					}
					if parsed.After(baseTime) {
						baseTime = parsed
					}
				}
			}
		}
	}
	if baseTime.IsZero() {
		baseTime = now
	}
	return baseTime
}

// EvaluateTTL computes the expiration timestamp and whether the preview has expired.
// TTL is measured from the most recent deploy/renewal/activity timestamp so active MRs extend automatically (L5).
func EvaluateTTL(preview *previewv1alpha1.PreviewEnvironment, now time.Time) (expiresAt time.Time, expired bool, remaining time.Duration, err error) {
	dur, err := time.ParseDuration(preview.EffectiveTTL())
	if err != nil {
		return time.Time{}, false, 0, fmt.Errorf("invalid ttl %q: %w", preview.EffectiveTTL(), err)
	}
	if dur <= 0 {
		return time.Time{}, false, 0, fmt.Errorf("ttl must be positive, got %s", dur)
	}

	baseTime := LatestActivityTime(preview, now)
	expiresAt = baseTime.Add(dur)
	remaining = expiresAt.Sub(now)
	return expiresAt, remaining <= 0, remaining, nil
}
