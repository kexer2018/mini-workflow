package service

import (
	"net"
	"net/http"
	"net/url"
	"strings"
)

type dshEgressSettings struct {
	NetworkMode   string
	EgressAllow   []string
	EgressNetwork string
	AllowPrivate  bool
}

// dshEgressSettingsForURL builds the network policy for one DSH container.
// Proxy mode is the secure default: the agent runs on an internal Docker
// network and can only reach the model provider through the per-run egress
// proxy allowlist.
func (s *Service) dshEgressSettingsForURL(containerBaseURL string) (dshEgressSettings, error) {
	mode := strings.ToLower(strings.TrimSpace(s.Config.DSHEgressMode))
	if mode == "" {
		mode = "proxy"
	}
	switch mode {
	case "proxy":
		allow := make([]string, 0, len(s.Config.DSHEgressAllow)+1)
		seen := map[string]bool{}
		add := func(rule string) {
			rule = strings.ToLower(strings.TrimSpace(rule))
			if rule != "" && !seen[rule] {
				seen[rule] = true
				allow = append(allow, rule)
			}
		}
		for _, rule := range s.Config.DSHEgressAllow {
			add(rule)
		}
		if rule := dshURLHostPort(containerBaseURL); rule != "" {
			add(rule)
		}
		if len(allow) == 0 {
			return dshEgressSettings{}, errf(http.StatusServiceUnavailable, "DSH_EGRESS_ALLOWLIST_EMPTY", "DSH 代理模式需要模型 provider 地址或 WB_DSH_EGRESS_ALLOW 白名单")
		}
		network := strings.TrimSpace(s.Config.DSHEgressNetwork)
		if network == "" {
			network = "wb-dsh-egress"
		}
		return dshEgressSettings{
			EgressAllow:   allow,
			EgressNetwork: network,
			AllowPrivate:  s.Config.DSHEgressAllowPrivate,
		}, nil
	case "bridge", "direct":
		network := strings.TrimSpace(s.Config.DSHNetwork)
		if network == "" {
			network = "bridge"
		}
		return dshEgressSettings{NetworkMode: network}, nil
	case "none":
		return dshEgressSettings{NetworkMode: "none"}, nil
	default:
		return dshEgressSettings{}, errf(http.StatusBadRequest, "INVALID_DSH_EGRESS_MODE", "WB_DSH_EGRESS_MODE 仅支持 proxy|bridge|none")
	}
}

func dshURLHostPort(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		if strings.EqualFold(u.Scheme, "https") {
			port = "443"
		} else {
			port = "80"
		}
	}
	return net.JoinHostPort(host, port)
}
