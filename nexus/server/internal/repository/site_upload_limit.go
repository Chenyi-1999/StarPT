package repository

import "context"

// SiteUploadLimitRule contains the public tracker identity and the per-torrent upload policy.
type SiteUploadLimitRule struct {
	ID                   int64
	BaseURL              string
	SpecialTrackerDomain string
	RatioThreshold       float64
	SeedSpeedLimit       int
}

func (r *SiteRepository) ListUploadLimitRules(ctx context.Context) ([]SiteUploadLimitRule, error) {
	var rules []SiteUploadLimitRule
	err := r.store.DB.WithContext(ctx).Table("sites").
		Select("id, COALESCE(base_url, '') AS base_url, COALESCE(special_tracker_domain, '') AS special_tracker_domain, ratio_threshold, seed_speed_limit").
		Scan(&rules).Error
	return rules, err
}
