package xray

import "encoding/json"

// privateRanges are destinations clients must never reach. Cascade runs in the
// host network, so without this a VLESS client could open the admin panel on
// 127.0.0.1 or hosts in private networks behind the server.
var privateRanges = []string{
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
	"172.16.0.0/12", "192.168.0.0/16", "::1/128", "fc00::/7", "fe80::/10",
}

type obj = map[string]any

// BuildConfig renders config.json for enabled settings and clients.
func BuildConfig(s Settings, clients []Client) ([]byte, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}

	users := []string{} // clients leaving directly
	marked, markedRules := []obj{}, []obj{}
	reality, xhttp := []obj{}, []obj{}
	for _, c := range clients {
		if !c.Enabled {
			continue
		}
		if c.Mark == 0 {
			users = append(users, c.ID)
		} else {
			// The kernel routes by the mark. IPv4 only: policy routes are IPv4.
			tag := "exit-" + c.ID
			marked = append(marked, obj{"tag": tag, "protocol": "freedom",
				"settings":       obj{"domainStrategy": "UseIPv4"},
				"streamSettings": obj{"sockopt": obj{"mark": c.Mark}}})
			markedRules = append(markedRules, obj{"type": "field", "user": []string{c.ID}, "outboundTag": tag})
		}
		reality = append(reality, obj{"id": c.UUID, "email": c.ID, "flow": "xtls-rprx-vision"})
		xhttp = append(xhttp, obj{"id": c.UUID, "email": c.ID})
	}

	inbounds := []obj{}
	if s.RealityEnabled {
		inbounds = append(inbounds, obj{
			"tag": "reality-in", "listen": "0.0.0.0", "port": s.RealityPort, "protocol": "vless",
			"settings": obj{"decryption": "none", "clients": reality},
			"streamSettings": obj{
				"network": "tcp", "security": "reality",
				"realitySettings": obj{
					"dest": s.RealityDest, "serverNames": []string{s.ServerName},
					"privateKey": s.PrivateKey, "shortIds": []string{s.ShortID},
				},
			},
		})
	}
	if s.XHTTPEnabled {
		inbounds = append(inbounds, obj{
			"tag": "xhttp-in", "listen": "127.0.0.1", "port": s.XHTTPPort, "protocol": "vless",
			"settings": obj{"decryption": "none", "clients": xhttp},
			"streamSettings": obj{
				"network": "xhttp", "security": "none",
				"xhttpSettings": obj{"path": "/" + s.XHTTPPath, "mode": "auto"},
			},
		})
	}

	rules := []obj{{"type": "field", "ip": privateRanges, "outboundTag": "block"}}
	if len(users) > 0 {
		rules = append(rules, obj{"type": "field", "user": users, "outboundTag": "direct"})
	}
	rules = append(rules, markedRules...)

	return json.MarshalIndent(obj{
		"log":      obj{"loglevel": "warning"},
		"inbounds": inbounds,
		// The first outbound is Xray's default: anything no rule claims is dropped.
		"outbounds": append([]obj{
			{"tag": "block", "protocol": "blackhole"},
			{"tag": "direct", "protocol": "freedom"},
		}, marked...),
		// IPOnDemand resolves domain names so that they cannot bypass the ip rule.
		"routing": obj{"domainStrategy": "IPOnDemand", "rules": rules},
	}, "", "  ")
}
