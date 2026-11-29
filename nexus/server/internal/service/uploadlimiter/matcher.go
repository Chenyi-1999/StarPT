package uploadlimiter

import (
	"math"
	"net"
	"net/url"
	"strings"

	"github.com/pt-nexus/server/internal/repository"
	"github.com/pt-nexus/server/internal/service/downloaderclient"
	"golang.org/x/net/publicsuffix"
)

type trackerMatcher struct {
	hosts     map[string]int64
	domains   map[string]int64
	aliases   map[string]int64
	policies  map[int64]repository.SiteUploadLimitRule
	hasPolicy bool
}

func newTrackerMatcher(rules []repository.SiteUploadLimitRule) trackerMatcher {
	matcher := trackerMatcher{
		hosts: make(map[string]int64), domains: make(map[string]int64), aliases: make(map[string]int64),
		policies: make(map[int64]repository.SiteUploadLimitRule),
	}
	for _, rule := range rules {
		if rule.ID <= 0 {
			continue
		}
		if host := trackerHost(rule.BaseURL); host != "" {
			addOwner(matcher.hosts, host, rule.ID)
			if domain := siteDomain(host); domain != "" {
				addOwner(matcher.domains, domain, rule.ID)
			}
		}
		for _, alias := range strings.Split(rule.SpecialTrackerDomain, ",") {
			if host := trackerHost(alias); host != "" {
				if strings.Contains(host, ".") || net.ParseIP(host) != nil {
					addOwner(matcher.hosts, host, rule.ID)
				} else {
					addOwner(matcher.aliases, host, rule.ID)
				}
			}
		}
		if rule.RatioThreshold > 0 && !math.IsInf(rule.RatioThreshold, 0) && rule.SeedSpeedLimit > 0 && rule.SeedSpeedLimit <= 1000 {
			matcher.policies[rule.ID] = rule
			matcher.hasPolicy = true
		}
	}
	return matcher
}

func addOwner(owners map[string]int64, key string, id int64) {
	if previous, exists := owners[key]; exists && previous != id {
		owners[key] = 0
	} else {
		owners[key] = id
	}
}

func (m trackerMatcher) owner(host string) int64 {
	if id, exact := m.hosts[host]; exact {
		return id
	}
	domain := siteDomain(host)
	if domain == "" {
		return 0
	}
	label, _, _ := strings.Cut(domain, ".")
	named, aliasExists := m.aliases[label]
	byDomain, domainExists := m.domains[domain]
	if aliasExists {
		if domainExists && named != byDomain {
			return 0
		}
		return named
	}
	return byDomain
}

func (m trackerMatcher) limit(state downloaderclient.TorrentUploadState) int {
	if len(state.Trackers) == 0 || state.Ratio < 0 || math.IsNaN(state.Ratio) || math.IsInf(state.Ratio, 0) {
		return 0
	}
	var site int64
	for _, announce := range state.Trackers {
		id := m.owner(trackerHost(announce))
		if id == 0 || (site != 0 && site != id) {
			return 0
		}
		site = id
	}
	rule, ok := m.policies[site]
	if !ok || state.Ratio < rule.RatioThreshold {
		return 0
	}
	return rule.SeedSpeedLimit
}

func trackerHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "//" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User != nil {
		return ""
	}
	switch parsed.Scheme {
	case "", "http", "https", "udp", "ws", "wss":
		return strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	default:
		return ""
	}
}

func siteDomain(host string) string {
	if net.ParseIP(host) != nil {
		return ""
	}
	domain, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return ""
	}
	return domain
}
