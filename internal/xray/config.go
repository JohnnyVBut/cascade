package xray

import (
	"encoding/json"
	"fmt"
	"log"
	"net"
)

// privateRanges are destinations clients must never reach. Cascade runs in the
// host network, so without this a VLESS client could open the admin panel on
// 127.0.0.1 or hosts in private networks behind the server. "::" reaches ::1.
var privateRanges = []string{
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
	"172.16.0.0/12", "192.168.0.0/16", "224.0.0.0/4", "240.0.0.0/4",
	"::/128", "::1/128", "fc00::/7", "fe80::/10", "ff00::/8",
}

// hostAddresses is replaced in tests.
var hostAddresses = net.InterfaceAddrs

// blockedRanges is privateRanges plus every address of this server: a connection
// to its own public address never crosses the outer interface, so the firewall
// rules of that interface would not stop it.
func blockedRanges() []string {
	out := append([]string{}, privateRanges...)
	addrs, err := hostAddresses()
	if err != nil {
		log.Printf("xray: cannot list the server's addresses: %v", err)
		return out
	}
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok || ipnet.IP.IsLoopback() || ipnet.IP.IsLinkLocalUnicast() || ipnet.IP.IsPrivate() {
			continue // already covered by privateRanges
		}
		bits := 128
		if ipnet.IP.To4() != nil {
			bits = 32
		}
		out = append(out, fmt.Sprintf("%s/%d", ipnet.IP, bits))
	}
	return out
}

// guardRules make a freedom outbound check the address it actually connects to,
// which routing rules cannot do when a name resolves differently the second time.
func guardRules(blocked []string) []obj {
	return []obj{{"action": "block", "ip": blocked}, {"action": "allow"}}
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

	blocked := blockedRanges()
	rules := []obj{{"type": "field", "ip": blocked, "outboundTag": "block"}}
	if len(users) > 0 {
		rules = append(rules, obj{"type": "field", "user": users, "outboundTag": "direct"})
	}
	rules = append(rules, markedRules...)

	direct := obj{"tag": "direct", "protocol": "freedom",
		"settings": obj{"finalRules": guardRules(blocked)}}
	for _, o := range marked {
		o["settings"].(obj)["finalRules"] = guardRules(blocked)
	}
	outbounds := append([]obj{{"tag": "block", "protocol": "blackhole"}, direct}, marked...)
	var dns obj
	if mark, _, _, ok := s.DNSRoute(); ok {
		// Xray resolves names itself (instead of the server's resolver) and its
		// queries leave through the chosen gateway only.
		dns = obj{"tag": "dns-query", "servers": []string{"tcp://1.1.1.1", "tcp://8.8.8.8"}, "queryStrategy": "UseIPv4"}
		// "Force", not "Use": "Use" silently falls back to the server's resolver
		// when the query fails, which is the leak this setting exists to stop.
		direct["settings"].(obj)["domainStrategy"] = "ForceIPv4"
		for _, o := range marked {
			o["settings"].(obj)["domainStrategy"] = "ForceIPv4"
		}
		outbounds = append(outbounds, obj{"tag": "dns-exit", "protocol": "freedom",
			"streamSettings": obj{"sockopt": obj{"mark": mark}}})
		rules = append([]obj{{"type": "field", "inboundTag": []string{"dns-query"}, "outboundTag": "dns-exit"}}, rules...)
	}

	config := obj{
		"log":      obj{"loglevel": "warning"},
		"inbounds": inbounds,
		// The first outbound is Xray's default: anything no rule claims is dropped.
		"outbounds": outbounds,
		// IPOnDemand resolves domain names so that they cannot bypass the ip rule.
		"routing": obj{"domainStrategy": "IPOnDemand", "rules": rules},
	}
	if dns != nil {
		config["dns"] = dns
	}
	return json.MarshalIndent(config, "", "  ")
}
