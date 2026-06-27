package tunnel

import (
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/dlclark/regexp2"

	"github.com/metacubex/mihomo/adapter/outboundgroup"
	C "github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/constant/provider"
	"github.com/metacubex/mihomo/log"
	"github.com/metacubex/mihomo/tunnel"
)

type SortMode int

const (
	Default SortMode = iota
	Title
	Delay
)

type Proxy struct {
	Name     string `json:"name"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle"`
	Type     string `json:"type"`
	Delay    int    `json:"delay"`
	IsGroup  bool   `json:"isGroup"`
}

type ProxyGroup struct {
	Type    string   `json:"type"`
	Now     string   `json:"now"`
	Proxies []*Proxy `json:"proxies"`
}

type groupTestMeta struct {
	TestURL        string `json:"testUrl"`
	ExpectedStatus string `json:"expectedStatus"`
	Fixed          string `json:"fixed"`
}

type sortableProxyList struct {
	list []*Proxy
	less func(a, b *Proxy) bool
}

func (s *sortableProxyList) Len() int {
	return len(s.list)
}

func (s *sortableProxyList) Less(i, j int) bool {
	return s.less(s.list[i], s.list[j])
}

func (s *sortableProxyList) Swap(i, j int) {
	s.list[i], s.list[j] = s.list[j], s.list[i]
}

func resolveGroupTestMeta(g outboundgroup.ProxyGroup) groupTestMeta {
	var meta groupTestMeta
	if g == nil {
		return meta
	}
	if raw, err := g.MarshalJSON(); err == nil {
		_ = json.Unmarshal(raw, &meta)
	}
	meta.TestURL = strings.TrimSpace(meta.TestURL)
	meta.ExpectedStatus = strings.TrimSpace(meta.ExpectedStatus)
	return meta
}

func firstProviderHealthCheckURL(g outboundgroup.ProxyGroup) string {
	if g == nil {
		return ""
	}
	for _, pd := range g.Providers() {
		if u := strings.TrimSpace(pd.HealthCheckURL()); u != "" {
			return u
		}
	}
	return ""
}

func resolveTestTarget(g outboundgroup.ProxyGroup, meta groupTestMeta, firstPdURL string, p C.Proxy) string {
	if g != nil && g.Type() != C.Selector && meta.TestURL != "" {
		return meta.TestURL
	}

	if meta.TestURL != "" && meta.TestURL != firstPdURL {
		return meta.TestURL
	}

	if pdName := p.ProxyInfo().ProviderName; pdName != "" {
		if pd := tunnel.Providers()[pdName]; pd != nil {
			if u := strings.TrimSpace(pd.HealthCheckURL()); u != "" {
				return u
			}
		}
	}

	if meta.TestURL != "" {
		return meta.TestURL
	}

	if firstPdURL != "" {
		return firstPdURL
	}

	return resolveHistoryOrDefaultURL(p.ExtraDelayHistories())
}

func resolveQueryDelayURL(g outboundgroup.ProxyGroup, meta groupTestMeta, firstPdURL string, p C.Proxy) string {
	target := resolveTestTarget(g, meta, firstPdURL, p)
	histories := p.ExtraDelayHistories()
	if len(histories) == 0 {
		return target
	}
	if _, ok := histories[target]; ok {
		return target
	}
	return resolveHistoryOrDefaultURL(histories)
}

func resolveHistoryOrDefaultURL(histories map[string]C.ProxyState) string {
	var (
		bestURL  string
		bestTime time.Time
	)
	for u, state := range histories {
		if u == "" {
			continue
		}
		var lastTime time.Time
		if n := len(state.History); n > 0 {
			lastTime = state.History[n-1].Time
		}
		if bestURL == "" || lastTime.After(bestTime) || (lastTime.Equal(bestTime) && u < bestURL) {
			bestURL = u
			bestTime = lastTime
		}
	}
	if bestURL != "" {
		return bestURL
	}
	return C.DefaultTestURL
}

func QueryProxyGroupNames(excludeNotSelectable bool) []string {
	mode := tunnel.Mode()

	if mode == tunnel.Direct {
		return []string{}
	}

	global := tunnel.Proxies()["GLOBAL"].Adapter().(outboundgroup.ProxyGroup)
	proxies := global.Providers()[0].Proxies()
	result := make([]string, 0, len(proxies)+1)

	if mode == tunnel.Global {
		result = append(result, "GLOBAL")
	}

	for _, p := range proxies {
		if g, ok := p.Adapter().(outboundgroup.ProxyGroup); ok {
			if !excludeNotSelectable || p.Type() == C.Selector {
				if g.Hidden() {
					continue
				}
				result = append(result, p.Name())
			}
		}
	}

	return result
}

func QueryProxyGroup(name string, sortMode SortMode, uiSubtitlePattern *regexp2.Regexp) *ProxyGroup {
	p := tunnel.Proxies()[name]

	if p == nil {
		log.Warnln("Query group `%s`: not found", name)

		return nil
	}

	g, ok := p.Adapter().(outboundgroup.ProxyGroup)
	if !ok {
		log.Warnln("Query group `%s`: invalid type %s", name, p.Type().String())

		return nil
	}

	proxies := convertProxies(g, g.Proxies(), uiSubtitlePattern)

	switch sortMode {
	case Title:
		wrapper := &sortableProxyList{
			list: proxies,
			less: func(a, b *Proxy) bool {
				return strings.Compare(a.Title, b.Title) < 0
			},
		}

		sort.Sort(wrapper)
	case Delay:
		wrapper := &sortableProxyList{
			list: proxies,
			less: func(a, b *Proxy) bool {
				return a.Delay < b.Delay
			},
		}

		sort.Sort(wrapper)
	case Default:
	default:
	}

	return &ProxyGroup{
		Type:    g.Type().String(),
		Now:     g.Now(),
		Proxies: proxies,
	}
}

func PatchSelector(selector, name string) bool {
	p := tunnel.Proxies()[selector]

	if p == nil {
		log.Warnln("Patch selector `%s`: not found", selector)

		return false
	}

	g, ok := p.Adapter().(outboundgroup.ProxyGroup)
	if !ok {
		log.Warnln("Patch selector `%s`: invalid type %s", selector, p.Type().String())

		return false
	}

	s, ok := g.(outboundgroup.SelectAble)
	if !ok {
		log.Warnln("Patch selector `%s`: invalid type %s", selector, p.Type().String())

		return false
	}

	if err := s.Set(name); err != nil {
		log.Warnln("Patch selector `%s`: %s", selector, err.Error())
	}

	log.Infoln("Patch selector %s -> %s", selector, name)

	closeConnByGroup(selector)

	return true
}

func convertProxies(g outboundgroup.ProxyGroup, proxies []C.Proxy, uiSubtitlePattern *regexp2.Regexp) []*Proxy {
	result := make([]*Proxy, 0, len(proxies))
	meta := resolveGroupTestMeta(g)
	firstPdURL := firstProviderHealthCheckURL(g)

	for _, p := range proxies {
		name := p.Name()
		title := name
		subtitle := p.Type().String()
		_, isGroup := p.Adapter().(outboundgroup.ProxyGroup)

		if uiSubtitlePattern != nil && !isGroup {
			runes := []rune(name)
			match, err := uiSubtitlePattern.FindRunesMatch(runes)
			if err == nil && match != nil {
				title = string(runes[:match.Index]) + string(runes[match.Index+match.Length:])
				subtitle = string(runes[match.Index : match.Index+match.Length])
			}
		}

		testURL := resolveQueryDelayURL(g, meta, firstPdURL, p)

		result = append(result, &Proxy{
			Name:     name,
			Title:    strings.TrimSpace(title),
			Subtitle: strings.TrimSpace(subtitle),
			Type:     p.Type().String(),
			Delay:    int(p.LastDelayForTestUrl(testURL)),
			IsGroup:  isGroup,
		})
	}
	return result
}

func collectProviders(providers []provider.ProxyProvider, uiSubtitlePattern *regexp2.Regexp) []*Proxy {
	result := make([]*Proxy, 0, 128)

	for _, p := range providers {
		pdURL := strings.TrimSpace(p.HealthCheckURL())

		for _, px := range p.Proxies() {
			name := px.Name()
			title := name
			subtitle := px.Type().String()
			_, isGroup := px.Adapter().(outboundgroup.ProxyGroup)

			if uiSubtitlePattern != nil && !isGroup {
				runes := []rune(name)
				match, err := uiSubtitlePattern.FindRunesMatch(runes)
				if err == nil && match != nil {
					title = string(runes[:match.Index]) + string(runes[match.Index+match.Length:])
					subtitle = string(runes[match.Index : match.Index+match.Length])
				}
			}

			testURL := pdURL
			if testURL == "" {
				testURL = resolveHistoryOrDefaultURL(px.ExtraDelayHistories())
			}

			result = append(result, &Proxy{
				Name:     name,
				Title:    strings.TrimSpace(title),
				Subtitle: strings.TrimSpace(subtitle),
				Type:     px.Type().String(),
				Delay:    int(px.LastDelayForTestUrl(testURL)),
				IsGroup:  isGroup,
			})
		}
	}

	return result
}
