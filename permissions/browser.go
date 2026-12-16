package permissions

import (
	"net/url"
	"strings"
	"unicode"
)

// BrowserFamily is what a rule names to cover every browser tool, as in Browser(domain:example.com).
const BrowserFamily = "Browser"

// IsBrowserTool reports whether name is a browser tool, such as BrowserOpen.
func IsBrowserTool(name string) bool {
	rest, ok := strings.CutPrefix(name, BrowserFamily)
	return ok && rest != "" && unicode.IsUpper(rune(rest[0]))
}

// URLSite is the site that a browser call loading rawURL goes to, written as the browser writes a URL's host, or ""
// when rawURL isn't an http or https URL with a host.
func URLSite(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" {
		return ""
	}
	if host := u.Hostname(); strings.Contains(host, ":") {
		return "[" + strings.ToLower(host) + "]"
	}
	return dialedHost(u.Hostname())
}

// SiteAccess is what a browser tool does to the site of its tab. The zero value is the strictest, so a tool that names
// none asks every time.
type SiteAccess int

const (
	// SiteAlwaysAsk runs code in the page or sends it files: each call asks, and no grant or family rule covers it.
	SiteAlwaysAsk SiteAccess = iota
	// SiteNone acts only on the session's own window and tab group.
	SiteNone
	// SiteRead reads the page.
	SiteRead
	// SiteOpen loads a page of the site.
	SiteOpen
	// SiteAct acts on the page, as a click or typing does.
	SiteAct
	// SiteDownload saves a file into the browser's downloads folder. Like SiteNone it needs no site, but it writes, so
	// plan mode and read-only mode refuse it.
	SiteDownload
)

// SiteGrant is the standing access to one site that a person gave the session.
type SiteGrant int

const (
	GrantNone SiteGrant = iota
	// GrantRead follows any approval of a call on the site: the person agreed to the agent seeing it.
	GrantRead
	// GrantAll follows only a person's "allow all actions on this site".
	GrantAll
)

// browserSitePrefix starts the confirm reason of a browser call that a site grant can answer; the site follows.
const browserSitePrefix = "browser action on "

// SiteConfirmReason is the confirm reason of a browser call on site.
func SiteConfirmReason(site string) string { return browserSitePrefix + site }

// ConfirmSite is the site whose grant would answer a confirm with this reason, or "" when none would: the reason of an
// ask rule or of a call that always asks carries more than a host.
func ConfirmSite(reason string) string {
	site, ok := strings.CutPrefix(reason, browserSitePrefix)
	if !ok || site == "" || strings.ContainsAny(site, " ;/:") {
		return ""
	}
	return site
}

// DecideSite decides a browser call by the site its tab is on, which the caller names, never the call's arguments: a
// model could put any site there. granted is what the session holds for that site. Deny rules outrank every mode and
// grant, ask rules every grant and allow rule.
func (e *Engine) DecideSite(tool string, access SiteAccess, site string, granted SiteGrant) Decision {
	remote, ceiling := e.RemoteTurn(), e.RemoteCeiling()
	site = dialedHost(site)
	rules := e.ruleSet()
	d := e.decideSiteInMode(rules, tool, access, site, granted, remote, ceiling)
	return e.withAskRule(d, remote, ceiling, func() (string, bool) { return rules.ask.asksSite(tool, site) })
}

func (e *Engine) decideSiteInMode(rules *ruleSet, tool string, access SiteAccess, site string, granted SiteGrant, remote bool, ceiling Mode) Decision {
	if reason, ok := rules.deny.deniesSite(tool, site); ok {
		return Decision{Allow: false, Reason: reason}
	}
	if access == SiteNone {
		return Decision{Allow: true}
	}
	mode := e.TurnModeForOrigin(remote, ceiling)
	if access == SiteDownload {
		switch {
		case mode == ModePlan || e.planGated():
			return Decision{Allow: false, Reason: tool + " can't download a file in plan mode"}
		case mode == ModeReadOnly:
			return Decision{Allow: false, Reason: tool + " can't download a file in read-only mode"}
		}
		return Decision{Allow: true}
	}
	ask := Decision{Allow: true, NeedsConfirm: true, Reason: SiteConfirmReason(site)}
	if access == SiteAlwaysAsk {
		ask.Reason = tool + " on " + site
	}
	if mode == ModePlan || e.planGated() {
		switch {
		case access == SiteRead && granted >= GrantRead:
			return Decision{Allow: true}
		case access == SiteRead, access == SiteOpen:
			return ask
		}
		return Decision{Allow: false, Reason: tool + " is not available in plan mode"}
	}
	// Code run in the page reaches everything the site's own scripts can, so in auto mode every rule that allows it is set aside, as NotebookRun's is.
	setAside := mode == ModeAuto || e.SessionMode() == ModeAuto
	if !remote && (access != SiteAlwaysAsk || !setAside) && rules.allow.matchesSite(tool, site, access != SiteAlwaysAsk) {
		return Decision{Allow: true}
	}
	switch mode {
	case ModeBypass:
		return Decision{Allow: true}
	case ModeReadOnly:
		if access != SiteRead {
			return Decision{Allow: false, Reason: tool + " is not available in read-only mode"}
		}
	case ModeAcceptEdits, ModeAuto:
	default:
		return Decision{Allow: false, Reason: "unknown permission mode"}
	}
	switch {
	case access == SiteRead && granted >= GrantRead, access != SiteAlwaysAsk && granted == GrantAll:
		return Decision{Allow: true}
	}
	return ask
}

// Strictest decides calls made together, such as the steps of a batch, as one: a denial of any refuses them all, and
// any that asks makes them ask once. The reason is the one that the fewest answers settle: an ask rule's, then that of
// a call that no grant covers, then the site's. So a site grant answers the calls only when it answers each.
func Strictest(ds ...Decision) Decision {
	out := Decision{Allow: true}
	for _, d := range ds {
		if !d.Allow {
			return d
		}
		if askWeight(d) > askWeight(out) {
			out = d
		}
	}
	return out
}

func askWeight(d Decision) int {
	switch {
	case !d.NeedsConfirm:
		return 0
	case d.AskRule:
		return 3
	case ConfirmSite(d.Reason) == "":
		return 2
	}
	return 1
}

// deniesSite says why a deny rule refuses a browser call on site.
func (d *Denylist) deniesSite(tool, site string) (string, bool) {
	if _, ok := d.DeniesTool(tool); ok {
		return "Permission to use " + tool + " has been denied.", true
	}
	if e, ok := d.siteRule(tool, site); ok {
		return "Permission to use " + tool + " on " + site + " has been denied by " + e.rule.Raw + ".", true
	}
	return "", false
}

// asksSite says which ask rule a browser call on site matches.
func (a *Asklist) asksSite(tool, site string) (string, bool) {
	if r, ok := a.wholeTool(tool); ok {
		return AskReason(r.Raw), true
	}
	if e, ok := a.siteRule(tool, site); ok {
		return AskReason(e.rule.Raw), true
	}
	return "", false
}

// siteRule finds the rule that names site for tool, its own or the family's.
func (l ruleList) siteRule(tool, site string) (ruleEntry, bool) {
	if site == "" {
		return ruleEntry{}, false
	}
	for _, e := range l.entries {
		if e.matches != nil && e.namesTool(tool) && e.matches.MatchString(site) {
			return e, true
		}
	}
	return ruleEntry{}, false
}

// matchesSite reports whether an allow rule pre-approves a browser call on site. A rule on the family covers the call
// only when family is set.
func (a *Allowlist) matchesSite(tool, site string, family bool) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, e := range a.entries {
		if covers := e.tool == tool || family && e.tool == BrowserFamily; !covers {
			continue
		}
		if e.whole || e.site != nil && site != "" && e.site.MatchString(site) {
			return true
		}
	}
	return false
}

// BlockedSites are the sites that the deny rules name for the browser tools; see Denylist.blockedSites.
func (e *Engine) BlockedSites() ([]string, bool) { return e.ruleSet().deny.blockedSites() }

// blockedSites are the sites that the deny rules covering BrowserOpen name, as the extension blocks them: example.com,
// or *.example.com. ok is false when a rule names sites that such a list can't carry, such as example.* or *: the
// browser would then load what the rule denies, so the caller must refuse every browser call.
func (d *Denylist) blockedSites() (sites []string, ok bool) {
	for _, e := range d.entries {
		if e.matches == nil || !e.namesTool("BrowserOpen") {
			continue
		}
		site, ok := blockedSite(e.content)
		if !ok {
			return nil, false
		}
		sites = append(sites, site)
	}
	return sites, true
}

func blockedSite(content string) (string, bool) {
	domain, _ := strings.CutPrefix(strings.TrimSpace(content), "domain:")
	domain = strings.TrimSpace(domain)
	host, subdomains := strings.CutPrefix(domain, "*.")
	host = dialedHost(host)
	if host == "" || strings.HasPrefix(host, ".") || strings.Contains(host, "..") || strings.ContainsFunc(host, func(r rune) bool {
		return (r < 'a' || 'z' < r) && (r < '0' || '9' < r) && r != '.' && r != '-'
	}) {
		return "", false
	}
	if subdomains {
		return "*." + host, true
	}
	return host, true
}
