package gate

import (
	"database/sql"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/rules"
	"murilinho/internal/store"
)

// Opening a page can also send data: the address itself reaches the site. So
// the engine opens alone only the sites the owner of this installation listed.
// The list lives in the profile and starts empty. Any other site asks.
const sitesKey, maxSites = "web_sites", 100

// SitesCmd is the command that lists and changes them.
var SitesCmd = regexp.MustCompile(`^sites(?: (status|liberar|tirar)(?: (\S+))?)?$`)
var siteName = regexp.MustCompile(`^(\*\.)?([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z][a-z0-9-]*[a-z0-9]$`)

// Slack turns a typed domain into <http://site|site>.
var siteLink = regexp.MustCompile(`^<?(?:https?://)?([^/|>]+)[^|>]*(?:\|[^>]*)?>?$`)

// Sites lists them.
func Sites(q store.Query) (out []string) {
	var raw string
	if q.QueryRow("SELECT value FROM config WHERE key=?", sitesKey).Scan(&raw) != nil || json.Unmarshal([]byte(raw), &out) != nil {
		return nil
	}
	return out
}

func siteListed(list []string, link string) bool {
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" && u.Port() != "443" || strings.Contains(link, "@") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, s := range list {
		if host == s || strings.HasPrefix(s, "*.") && strings.HasSuffix(host, s[1:]) {
			return true
		}
	}
	return false
}

// KnownRead is rules.AutoApproved plus the sites of this installation.
func KnownRead(q store.Query, root, mode, method string, p Event) bool {
	if rules.AutoApproved(mode, root, method, p) {
		return true
	}
	return mode == engine.ModeRisk && method == engine.ClaudeTool && p.Str("tool_name") == "WebFetch" && siteListed(Sites(q), base.Map(p["input"]).Str("url"))
}

// SetSites runs that command.
func SetSites(tx *sql.Tx, m []string) (string, error) {
	list := Sites(tx)
	if m[1] == "liberar" || m[1] == "tirar" {
		name := ""
		if link := siteLink.FindStringSubmatch(strings.ToLower(m[2])); link != nil {
			name = link[1]
		}
		// A wildcard needs a domain of its own below it, never a whole ending.
		if !siteName.MatchString(name) || strings.HasPrefix(name, "*.") && strings.Count(name, ".") < 2 {
			return "Informe só o domínio, como sites liberar docs.aws.amazon.com ou sites liberar *.istio.io.", nil
		}
		at := slices.Index(list, name)
		switch {
		case m[1] == "liberar" && at < 0:
			if len(list) >= maxSites {
				return "A lista já tem 100 sites. Tire algum antes.", nil
			}
			list = append(list, name)
			slices.Sort(list)
		case m[1] == "tirar" && at < 0:
			return name + " não está na lista.", nil
		case m[1] == "tirar":
			list = slices.Delete(list, at, at+1)
		}
		if _, err := tx.Exec("INSERT OR REPLACE INTO config VALUES(?,?)", sitesKey, base.JSON(list)); err != nil {
			return "", err
		}
	}
	if len(list) == 0 {
		return "Nenhum site liberado nesta instalação. No modo perigoso, abrir uma página pede aprovação. Para liberar: sites liberar DOMÍNIO.", nil
	}
	return "Sites que o motor abre sem perguntar nesta instalação: " + strings.Join(list, ", ") + ".", nil
}
