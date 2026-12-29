package xray

import (
	"encoding/json"
	"fmt"
)

// BuildLinkConfig renders the config of the link process for all enabled links.
func BuildLinkConfig(links []Link) ([]byte, error) {
	inbounds, outbounds, rules := []obj{}, []obj{{"tag": "block", "protocol": "blackhole"}}, []obj{}

	for _, l := range links {
		if !l.Enabled {
			continue
		}
		if err := l.Validate(); err != nil {
			return nil, fmt.Errorf("link %q: %w", l.Name, err)
		}
		tag := l.Interface()
		if l.Send {
			inbounds = append(inbounds, obj{"tag": "tun-" + tag, "protocol": "tun",
				"settings": obj{"name": tag, "MTU": 1400}})
		}
		if l.Accept {
			outbounds = append(outbounds, obj{"tag": "exit-" + tag, "protocol": "freedom",
				"settings": obj{"finalRules": exitRules(l.AllowedNetworks)}})
		}

		if l.Mode == LinkListen {
			users := []obj{}
			if l.Send {
				// Traffic travels back over the connection the remote opened.
				users = append(users, obj{"id": l.UUIDReverse, "email": "rev-" + tag,
					"flow": "xtls-rprx-vision", "reverse": obj{"tag": "r-" + tag}})
				rules = append(rules, obj{"type": "field", "inboundTag": []string{"tun-" + tag}, "outboundTag": "r-" + tag})
			}
			if l.Accept {
				users = append(users, obj{"id": l.UUIDForward, "email": "fwd-" + tag, "flow": "xtls-rprx-vision"})
				rules = append(rules, obj{"type": "field", "user": []string{"fwd-" + tag}, "outboundTag": "exit-" + tag})
			}
			inbounds = append(inbounds, obj{
				"tag": "in-" + tag, "listen": "0.0.0.0", "port": l.Port, "protocol": "vless",
				"settings": obj{"decryption": "none", "clients": users},
				"streamSettings": obj{"network": "tcp", "security": "reality", "realitySettings": obj{
					"dest": l.Dest, "serverNames": []string{l.ServerName},
					"privateKey": l.PrivateKey, "shortIds": []string{l.ShortID},
				}},
			})
			continue
		}

		stream := obj{"network": "tcp", "security": "reality", "realitySettings": obj{
			"serverName": l.ServerName, "fingerprint": "chrome",
			"publicKey": l.PublicKey, "shortId": l.ShortID,
		}}
		server := func(id string) obj {
			return obj{"address": l.Address, "port": l.Port, "id": id,
				"encryption": "none", "flow": "xtls-rprx-vision"}
		}
		if l.Send {
			outbounds = append(outbounds, obj{"tag": "out-" + tag, "protocol": "vless",
				"settings": server(l.UUIDForward), "streamSettings": stream})
			rules = append(rules, obj{"type": "field", "inboundTag": []string{"tun-" + tag}, "outboundTag": "out-" + tag})
		}
		if l.Accept {
			settings := server(l.UUIDReverse)
			settings["reverse"] = obj{"tag": "from-" + tag}
			outbounds = append(outbounds, obj{"tag": "rev-" + tag, "protocol": "vless",
				"settings": settings, "streamSettings": stream})
			rules = append(rules, obj{"type": "field", "inboundTag": []string{"from-" + tag}, "outboundTag": "exit-" + tag})
		}
	}

	return json.MarshalIndent(obj{
		"log":      obj{"loglevel": "warning"},
		"inbounds": inbounds,
		// The first outbound is the default: anything no rule claims is dropped.
		"outbounds": outbounds,
		"routing":   obj{"rules": rules},
	}, "", "  ")
}

// exitRules decides what the remote server may reach through this one: the
// listed networks, then nothing else that is private, then the internet.
func exitRules(allowed []string) []obj {
	rules := []obj{}
	if len(allowed) > 0 {
		rules = append(rules, obj{"action": "allow", "ip": allowed})
	}
	return append(rules,
		obj{"action": "block", "ip": blockedRanges()},
		obj{"action": "allow"})
}
