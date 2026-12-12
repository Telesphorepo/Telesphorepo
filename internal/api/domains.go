package api

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/Telesphorepo/Telesphorepo/internal/httpx"
	"github.com/Telesphorepo/Telesphorepo/internal/module"
	"github.com/Telesphorepo/Telesphorepo/internal/route"
	"github.com/Telesphorepo/Telesphorepo/internal/settings"
)

type domainsResponse struct {
	Canonical canonicalDomain      `json:"canonical"`
	Aliases   []string             `json:"aliases"`
	Repos     []repoDomainEntry    `json:"repos"`
	Service   []module.ServiceHost `json:"service"`
}

type canonicalDomain struct {
	URL  string `json:"url"`
	Host string `json:"host"`
}

type repoDomainEntry struct {
	Host   string `json:"host"`
	Repo   string `json:"repo"`
	Format string `json:"format"`
}

// listDomains returns the bird's-eye map of every hostname the server answers for: canonical base
// URL, redirect aliases, repository domains (with repo formats resolved in one batch query), and
// active module service hosts (Docker upload host, IP probe hosts, etc.).
func (a *API) listDomains(w http.ResponseWriter, r *http.Request, _ *route.Call) {
	snap := a.settings.Current()

	baseURL := settings.BaseURL.Get(snap)
	baseHost := ""
	if baseURL != "" {
		if u, err := url.Parse(baseURL); err == nil {
			baseHost = strings.ToLower(u.Hostname())
		}
	}

	aliases := settings.AliasDomains.Get(snap)
	if aliases == nil {
		aliases = []string{}
	}

	repoMap := settings.DomainsOf(snap)
	hosts := make([]string, 0, len(repoMap))
	names := make([]string, 0, len(repoMap))
	for h, name := range repoMap {
		hosts = append(hosts, h)
		names = append(names, name)
	}
	slices.Sort(hosts)

	found, err := a.repos.ByNames(r.Context(), names)
	if err != nil {
		route.Fail(w, r, err)
		return
	}
	repoEntries := make([]repoDomainEntry, 0, len(hosts))
	for _, h := range hosts {
		name := repoMap[h]
		format := ""
		if repo := found[name]; repo != nil {
			format = repo.Format
		}
		repoEntries = append(repoEntries, repoDomainEntry{Host: h, Repo: name, Format: format})
	}

	var service []module.ServiceHost
	if a.h.ServiceHosts != nil {
		service = a.h.ServiceHosts(snap)
	}
	if service == nil {
		service = []module.ServiceHost{}
	}

	httpx.WriteJSON(w, http.StatusOK, domainsResponse{
		Canonical: canonicalDomain{URL: baseURL, Host: baseHost},
		Aliases:   aliases,
		Repos:     repoEntries,
		Service:   service,
	})
}
