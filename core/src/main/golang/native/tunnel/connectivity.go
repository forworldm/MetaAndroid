package tunnel

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/metacubex/mihomo/adapter/outboundgroup"
	"github.com/metacubex/mihomo/common/utils"
	C "github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/constant/provider"
	"github.com/metacubex/mihomo/log"
	"github.com/metacubex/mihomo/tunnel"
)

const defaultHealthCheckTimeout = 5 * time.Second

func HealthCheck(name string) {
	p := tunnel.Proxies()[name]

	if p == nil {
		log.Warnln("Request health check for `%s`: not found", name)

		return
	}

	g, ok := p.Adapter().(outboundgroup.ProxyGroup)
	if !ok {
		log.Warnln("Request health check for `%s`: invalid type %s", name, p.Type().String())

		return
	}

	wg := &sync.WaitGroup{}

	for _, pr := range g.Providers() {
		wg.Add(1)

		go func(provider provider.ProxyProvider) {
			defer wg.Done()

			provider.HealthCheck()
		}(pr)
	}

	wg.Wait()

	if u, ok := g.(*outboundgroup.URLTest); ok {
		meta := resolveGroupTestMeta(g)
		u.ForceSet(meta.Fixed)
	}
}

func HealthCheckAll() {
	for _, g := range QueryProxyGroupNames(false) {
		go func(group string) {
			HealthCheck(group)
		}(g)
	}
}

func HealthCheckProxy(groupName string, proxyName string) {
	var (
		g      outboundgroup.ProxyGroup
		target C.Proxy
	)

	if groupName != "" {
		p := tunnel.Proxies()[groupName]
		if p == nil {
			log.Warnln("Request health check for proxy `%s` in group `%s`: group not found", proxyName, groupName)
			return
		}

		var ok bool
		g, ok = p.Adapter().(outboundgroup.ProxyGroup)
		if !ok {
			log.Warnln("Request health check for proxy `%s` in group `%s`: not a proxy group", proxyName, groupName)
			return
		}

		for _, proxy := range g.Proxies() {
			if proxy.Name() == proxyName {
				target = proxy
				break
			}
		}

		if target == nil {
			log.Warnln("Request health check for proxy `%s` in group `%s`: proxy not found", proxyName, groupName)
			return
		}
	} else {
		target = tunnel.Proxies()[proxyName]
		if target == nil {
			log.Warnln("Request health check for proxy `%s`: not found", proxyName)
			return
		}
	}

	meta := resolveGroupTestMeta(g)
	firstPdURL := firstProviderHealthCheckURL(g)
	testURL := resolveTestTarget(g, meta, firstPdURL, target)
	expectedStatus := resolveExpectedStatus(groupName, meta, target)

	ctx, cancel := context.WithTimeout(context.Background(), defaultHealthCheckTimeout)
	defer cancel()

	if _, err := target.URLTest(ctx, testURL, expectedStatus); err != nil {
		log.Warnln("Request health check for proxy `%s` in group `%s`: %s", proxyName, groupName, err.Error())
	}

	if u, ok := g.(*outboundgroup.URLTest); ok {
		u.ForceSet(meta.Fixed)
	}
}

func resolveExpectedStatus(groupName string, meta groupTestMeta, target C.Proxy) utils.IntRanges[uint16] {
	rawStatus := strings.TrimSpace(meta.ExpectedStatus)

	if rawStatus == "" {
		var pd provider.ProxyProvider
		if pdName := target.ProxyInfo().ProviderName; pdName != "" {
			pd = tunnel.Providers()[pdName]
		} else if groupName != "" {
			pd = tunnel.Providers()[groupName]
		}

		if m, ok := pd.(json.Marshaler); ok {
			if raw, err := m.MarshalJSON(); err == nil {
				var pdMeta struct {
					ExpectedStatus string `json:"expectedStatus"`
				}
				if json.Unmarshal(raw, &pdMeta) == nil {
					rawStatus = strings.TrimSpace(pdMeta.ExpectedStatus)
				}
			}
		}
	}

	if rawStatus == "" {
		return nil
	}

	ranges, err := utils.NewUnsignedRanges[uint16](rawStatus)
	if err != nil {
		return nil
	}
	return ranges
}
