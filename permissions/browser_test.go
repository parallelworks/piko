package permissions

import (
	"encoding/json"
	"slices"
	"testing"
)

type siteOutcome int

const (
	siteRuns siteOutcome = iota
	siteAsks
	siteAskRule
	siteDenied
)

func (o siteOutcome) String() string {
	return [...]string{"runs", "asks", "ask rule", "denied"}[o]
}

func outcomeOf(d Decision) siteOutcome {
	switch {
	case !d.Allow:
		return siteDenied
	case d.AskRule:
		return siteAskRule
	case d.NeedsConfirm:
		return siteAsks
	}
	return siteRuns
}

func TestDecideSite(t *testing.T) {
	cases := []struct {
		name    string
		mode    Mode
		remote  bool
		rules   []Rule
		tool    string
		access  SiteAccess
		site    string
		granted SiteGrant
		want    siteOutcome
	}{
		{name: "the session's own group needs no site", mode: ModeAcceptEdits, tool: "BrowserTabs", access: SiteNone, want: siteRuns},
		{name: "a read on a new site asks", mode: ModeAcceptEdits, tool: "BrowserSnapshot", access: SiteRead, site: "example.com", want: siteAsks},
		{name: "a read on a site with any grant runs", mode: ModeAcceptEdits, tool: "BrowserSnapshot", access: SiteRead, site: "example.com", granted: GrantRead, want: siteRuns},
		{name: "a read grant doesn't cover an action", mode: ModeAcceptEdits, tool: "BrowserClick", access: SiteAct, site: "example.com", granted: GrantRead, want: siteAsks},
		{name: "allow all covers an action", mode: ModeAcceptEdits, tool: "BrowserClick", access: SiteAct, site: "example.com", granted: GrantAll, want: siteRuns},
		{name: "allow all covers opening a page", mode: ModeAcceptEdits, tool: "BrowserOpen", access: SiteOpen, site: "example.com", granted: GrantAll, want: siteRuns},
		{name: "no grant covers code", mode: ModeAcceptEdits, tool: "BrowserEval", access: SiteAlwaysAsk, site: "example.com", granted: GrantAll, want: siteAsks},
		{name: "auto mode reviews an action", mode: ModeAuto, tool: "BrowserClick", access: SiteAct, site: "example.com", granted: GrantRead, want: siteAsks},
		{name: "bypass runs an action", mode: ModeBypass, tool: "BrowserClick", access: SiteAct, site: "example.com", want: siteRuns},
		{name: "read-only reads a granted site", mode: ModeReadOnly, tool: "BrowserSnapshot", access: SiteRead, site: "example.com", granted: GrantRead, want: siteRuns},
		{name: "read-only asks for a new site", mode: ModeReadOnly, tool: "BrowserSnapshot", access: SiteRead, site: "example.com", want: siteAsks},
		{name: "read-only refuses to open a page", mode: ModeReadOnly, tool: "BrowserOpen", access: SiteOpen, site: "example.com", granted: GrantAll, want: siteDenied},
		{name: "read-only refuses an action", mode: ModeReadOnly, tool: "BrowserClick", access: SiteAct, site: "example.com", granted: GrantAll, want: siteDenied},
		{name: "read-only refuses code", mode: ModeReadOnly, tool: "BrowserEval", access: SiteAlwaysAsk, site: "example.com", want: siteDenied},
		{name: "plan mode reads a granted site", mode: ModePlan, tool: "BrowserSnapshot", access: SiteRead, site: "example.com", granted: GrantRead, want: siteRuns},
		{name: "plan mode asks before it opens a page, even on a granted site", mode: ModePlan, tool: "BrowserOpen", access: SiteOpen, site: "example.com", granted: GrantAll, want: siteAsks},
		{name: "plan mode refuses an action", mode: ModePlan, tool: "BrowserClick", access: SiteAct, site: "example.com", granted: GrantAll, want: siteDenied},
		{name: "plan mode refuses code", mode: ModePlan, tool: "BrowserEval", access: SiteAlwaysAsk, site: "example.com", want: siteDenied},
		{name: "a download runs without a site", mode: ModeAcceptEdits, tool: "BrowserRecord", access: SiteDownload, want: siteRuns},
		{name: "auto mode runs a download", mode: ModeAuto, tool: "BrowserRecord", access: SiteDownload, want: siteRuns},
		{name: "read-only refuses a download", mode: ModeReadOnly, tool: "BrowserRecord", access: SiteDownload, want: siteDenied},
		{name: "plan mode refuses a download", mode: ModePlan, tool: "BrowserRecord", access: SiteDownload, want: siteDenied},
		{name: "a deny rule refuses a download", mode: ModeBypass, rules: deny("BrowserRecord"), tool: "BrowserRecord", access: SiteDownload, want: siteDenied},
		{name: "an ask rule asks before a download", mode: ModeAcceptEdits, rules: ask("BrowserRecord"), tool: "BrowserRecord", access: SiteDownload, want: siteAskRule},
		{name: "a family deny refuses the site", mode: ModeBypass, rules: deny("Browser(domain:example.com)"), tool: "BrowserSnapshot", access: SiteRead, site: "example.com", granted: GrantAll, want: siteDenied},
		{name: "a family deny matches the host exactly", mode: ModeAcceptEdits, rules: deny("Browser(domain:example.com)"), tool: "BrowserOpen", access: SiteOpen, site: "www.example.com", want: siteAsks},
		{name: "a subdomain deny skips the apex", mode: ModeAcceptEdits, rules: deny("Browser(domain:*.example.com)"), tool: "BrowserOpen", access: SiteOpen, site: "example.com", want: siteAsks},
		{name: "a subdomain deny covers a subdomain", mode: ModeAcceptEdits, rules: deny("Browser(domain:*.example.com)"), tool: "BrowserOpen", access: SiteOpen, site: "a.b.example.com", want: siteDenied},
		{name: "a deny matches the host as the browser writes it", mode: ModeAcceptEdits, rules: deny("Browser(domain:bücher.example)"), tool: "BrowserOpen", access: SiteOpen, site: "xn--bcher-kva.example", want: siteDenied},
		{name: "a deny of every site refuses the group too", mode: ModeAcceptEdits, rules: deny("Browser"), tool: "BrowserTabs", access: SiteNone, want: siteDenied},
		{name: "a deny on one tool leaves the others", mode: ModeAcceptEdits, rules: deny("BrowserClick(domain:example.com)"), tool: "BrowserOpen", access: SiteOpen, site: "example.com", granted: GrantAll, want: siteRuns},
		{name: "a family allow runs an action", mode: ModeAcceptEdits, rules: allow("Browser(domain:example.com)"), tool: "BrowserClick", access: SiteAct, site: "example.com", want: siteRuns},
		{name: "a family allow doesn't run code", mode: ModeAcceptEdits, rules: allow("Browser(domain:example.com)"), tool: "BrowserEval", access: SiteAlwaysAsk, site: "example.com", want: siteAsks},
		{name: "an allow on the code tool runs it", mode: ModeAcceptEdits, rules: allow("BrowserEval(domain:example.com)"), tool: "BrowserEval", access: SiteAlwaysAsk, site: "example.com", want: siteRuns},
		{name: "auto mode sets aside an allow on code", mode: ModeAuto, rules: allow("BrowserEval(domain:example.com)"), tool: "BrowserEval", access: SiteAlwaysAsk, site: "example.com", want: siteAsks},
		{name: "a remote turn sets aside allow rules", mode: ModeAcceptEdits, remote: true, rules: allow("Browser(domain:example.com)"), tool: "BrowserClick", access: SiteAct, site: "example.com", want: siteAsks},
		{name: "an allow for another site asks", mode: ModeAcceptEdits, rules: allow("Browser(domain:example.com)"), tool: "BrowserClick", access: SiteAct, site: "evil.test", want: siteAsks},
		{name: "an ask rule outranks allow all", mode: ModeAcceptEdits, rules: ask("Browser(domain:example.com)"), tool: "BrowserClick", access: SiteAct, site: "example.com", granted: GrantAll, want: siteAskRule},
		{name: "an ask rule outranks bypass", mode: ModeBypass, rules: ask("Browser(domain:example.com)"), tool: "BrowserSnapshot", access: SiteRead, site: "example.com", want: siteAskRule},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := NewEngine(c.mode, nil)
			e.SetRules(c.rules)
			e.SetRemoteTurn(c.remote)
			d := e.DecideSite(c.tool, c.access, c.site, c.granted)
			if got := outcomeOf(d); got != c.want {
				t.Errorf("DecideSite = %v (%+v), want %v", got, d, c.want)
			}
		})
	}
}

func TestDecideSitePlanGatesAFollowingChild(t *testing.T) {
	parent := NewEngine(ModePlan, nil)
	child := NewEngine(ModeAcceptEdits, nil)
	child.Follow(parent, ModeBypass)
	if d := child.DecideSite("BrowserClick", SiteAct, "example.com", GrantAll); d.Allow {
		t.Errorf("a child of a plan session clicked: %+v", d)
	}
}

func TestBrowserToolsDecideInTheirOwnExecute(t *testing.T) {
	e := NewEngine(ModePlan, nil)
	if d := e.Decide("BrowserClick", json.RawMessage(`{"site":"example.com"}`)); !d.Allow || d.NeedsConfirm {
		t.Errorf("Decide = %+v; the tool decides by its tab's site, not by its arguments", d)
	}
	e.SetRules(deny("Browser"))
	if d := e.Decide("BrowserClick", json.RawMessage(`{}`)); d.Allow {
		t.Errorf("a deny on the family let BrowserClick through: %+v", d)
	}
}

func TestStrictestDecidesCallsMadeTogether(t *testing.T) {
	runs := Decision{Allow: true}
	site := Decision{Allow: true, NeedsConfirm: true, Reason: SiteConfirmReason("example.com")}
	code := Decision{Allow: true, NeedsConfirm: true, Reason: "BrowserEval on example.com"}
	rule := Decision{Allow: true, NeedsConfirm: true, Reason: AskReason("Browser(domain:example.com)"), AskRule: true}
	denied := Decision{Reason: "Permission to use BrowserEval has been denied."}
	cases := []struct {
		name string
		ds   []Decision
		want Decision
	}{
		{"calls that all run", []Decision{runs, runs}, runs},
		{"one that asks for its site", []Decision{runs, site, runs}, site},
		{"code outranks the site, whose grant can't answer it", []Decision{site, code, site}, code},
		{"an ask rule outranks both", []Decision{code, rule, site}, rule},
		{"a denial refuses them all", []Decision{rule, denied, site}, denied},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Strictest(tc.ds...); got != tc.want {
				t.Errorf("Strictest = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestSiteConfirmReasonOffersAGrantOnlyForAHost(t *testing.T) {
	cases := map[string]string{
		SiteConfirmReason("example.com"):                                         "example.com",
		SiteConfirmReason("example.com") + "; " + AskReason("Browser(domain:x)"): "",
		"BrowserEval on example.com":                                             "",
		ShellConfirmReason:                                                       "",
	}
	for reason, want := range cases {
		if got := ConfirmSite(reason); got != want {
			t.Errorf("ConfirmSite(%q) = %q, want %q", reason, got, want)
		}
	}
}

func TestBrowserRulesAreEnforceable(t *testing.T) {
	cases := map[string]bool{
		"Browser":                           true,
		"Browser(domain:example.com)":       true,
		"BrowserOpen(domain:*.example.com)": true,
		"Browser(example.com)":              false,
		"BrowserClik(domain:example.com)":   false,
	}
	for rule, enforceable := range cases {
		if got := Unenforceable(rule) == ""; got != enforceable {
			t.Errorf("Unenforceable(%q) = %q", rule, Unenforceable(rule))
		}
	}
}

func TestIsBrowserTool(t *testing.T) {
	for name, want := range map[string]bool{"BrowserOpen": true, "Browser": false, "Browsers": false, "mcp__x__BrowserOpen": false} {
		if got := IsBrowserTool(name); got != want {
			t.Errorf("IsBrowserTool(%q) = %v", name, got)
		}
	}
}

func deny(raw ...string) []Rule  { return rulesOf(KindDeny, raw) }
func allow(raw ...string) []Rule { return rulesOf(KindAllow, raw) }
func ask(raw ...string) []Rule   { return rulesOf(KindAsk, raw) }

func rulesOf(kind RuleKind, raw []string) []Rule {
	rules := make([]Rule, len(raw))
	for i, r := range raw {
		rules[i] = Rule{Raw: r, Source: SourceUser, Kind: kind}
	}
	return rules
}

func TestBlockedSitesCarryOnlyPlainHosts(t *testing.T) {
	cases := []struct {
		rules []string
		sites []string
		ok    bool
	}{
		{[]string{"Browser(domain:Bank.Example)", "Browser(domain:*.mail.example)"}, []string{"bank.example", "*.mail.example"}, true},
		{[]string{"Browser(domain:bücher.example)"}, []string{"xn--bcher-kva.example"}, true},
		{[]string{"BrowserOpen(domain:open.example)", "Browser*(domain:glob.example)"}, []string{"open.example", "glob.example"}, true},
		{[]string{"BrowserClick(domain:click.example)", "WebFetch(domain:fetch.example)", "Bash(rm *)"}, nil, true},
		{[]string{"Browser(domain:example.*)"}, nil, false},
		{[]string{"Browser(domain:*)"}, nil, false},
		{[]string{"Browser(domain:example.com:8443)"}, nil, false},
	}
	for _, c := range cases {
		sites, ok := denyRules(c.rules...).blockedSites()
		if ok != c.ok || !slices.Equal(sites, c.sites) {
			t.Errorf("blockedSites(%q) = %q, %v; want %q, %v", c.rules, sites, ok, c.sites, c.ok)
		}
	}
}

func TestURLSiteIsTheHostTheBrowserLoads(t *testing.T) {
	cases := map[string]string{
		"https://Example.COM/login?next=/":   "example.com",
		"http://user:pw@bücher.example:8080": "xn--bcher-kva.example",
		"https://[::1]:8443/":                "[::1]",
		"HTTPS://example.com":                "example.com",
		"file:///etc/passwd":                 "",
		"javascript:alert(1)":                "",
		"chrome://settings":                  "",
		"example.com":                        "",
		"https:///path":                      "",
	}
	for raw, want := range cases {
		if got := URLSite(raw); got != want {
			t.Errorf("URLSite(%q) = %q, want %q", raw, got, want)
		}
	}
}
