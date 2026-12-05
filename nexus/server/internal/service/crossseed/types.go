package crossseed

import (
	"sync"

	"github.com/pt-nexus/server/internal/repository"
)

type CrossSeedQueryParams struct {
	Page                  int
	PageSize              int
	Search                string
	PathFilters           []string
	IsDeleted             string
	SeedingStatus         string
	ExcludeTargetSites    string
	ReviewStatus          string
	IncludeUniquePaths    bool
	VideoOnly             bool
	HideRestrictedTags    bool
	HideEpisodeTags       bool
	IncludeTaggedReviewed bool
}

type CrossSeedService struct {
	repo              *repository.CrossSeedRepository
	presenceConfig    func() map[string]any
	presenceRecheckMu sync.Mutex
}

func NewCrossSeedService(repo *repository.CrossSeedRepository) *CrossSeedService {
	return &CrossSeedService{repo: repo}
}
