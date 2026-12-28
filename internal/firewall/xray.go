package firewall

// VLESS clients have no address or interface of their own: their traffic is
// made by Xray on this server and carries a mark. It passes OUTPUT, not
// PREROUTING, so it is handled here.
//
//   - exit through a gateway or group: a hidden PBR rule whose fwmark is the
//     client's mark, so failover and restore work as for any rule;
//   - exit by the PBR rules: the rules are repeated in the FIREWALL_XRAY chain,
//     which re-marks the traffic with the fwmark of the matching rule.

import (
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/JohnnyVBut/cascade/internal/util"
)

// XrayClient is what the firewall needs to know about a VLESS client.
type XrayClient struct {
	ID      string
	Name    string
	Mark    int    // mark Xray puts on its traffic; 0 = leaves directly
	Rules   bool   // exit is decided by the PBR rules
	Gateway string // or: gateway ID
	Group   string // or: gateway group ID
}

const (
	xrayRulesMatch  = "-m mark --mark 0x10000/0xffff0000" // every "by rules" client
	xrayOutputMatch = xrayRulesMatch + " -j FIREWALL_XRAY"
	clientExitID    = "xray-" // prefix of the hidden rules' IDs
	clientExitMarks = 0x20000 // marks of clients bound to a gateway or group
)

// SetXrayClients registers where to read the VLESS clients from.
func (m *Manager) SetXrayClients(fn func() []XrayClient) { m.xrayClients = fn }

// isXrayInterface reports rules that apply to VLESS clients only: "xray" for all
// of them, "xray:<client id>" for one.
func isXrayInterface(iface string) bool {
	if iface == "xray" {
		return true
	}
	id, ok := strings.CutPrefix(iface, "xray:")
	if !ok || id == "" {
		return false
	}
	return strings.Trim(id, "0123456789abcdef-") == ""
}

func isPBRRule(r *Rule) bool {
	return strings.EqualFold(r.Action, "accept") && (r.GatewayID != "" || r.GatewayGroupID != "")
}

func isClientExit(r *Rule) bool { return strings.HasPrefix(r.ID, clientExitID) }

func (m *Manager) clients() []XrayClient {
	if m.xrayClients == nil {
		return nil
	}
	return m.xrayClients()
}

// clientExitRules are the hidden rules of clients bound to a gateway or group.
func (m *Manager) clientExitRules() []Rule {
	var out []Rule
	for _, c := range m.clients() {
		if c.Mark == 0 || c.Rules || (c.Gateway == "" && c.Group == "") {
			continue
		}
		mark := c.Mark
		out = append(out, Rule{
			ID: clientExitID + c.ID, RuleType: "rule", Name: "VLESS client " + c.Name,
			Enabled: true, Action: "accept", Order: -5, // ip rule priority 950, before user rules
			GatewayID: c.Gateway, GatewayGroupID: c.Group, Fwmark: &mark,
		})
	}
	return out
}

// routedRules is every rule that owns a routing table.
func (m *Manager) routedRules() ([]Rule, error) {
	rules, err := m.GetRules()
	if err != nil {
		return nil, err
	}
	return append(rules, m.clientExitRules()...), nil
}

// cleanupClientExitRules removes ip rules of clients that changed or are gone.
func (m *Manager) cleanupClientExitRules() {
	if m.xrayClients == nil {
		return
	}
	out, err := util.Exec("ip rule show", 5*time.Second, false)
	if err != nil {
		return
	}
	for _, mark := range marksInRange(out, clientExitMarks, clientExitMarks+0x10000) {
		util.Exec(fmt.Sprintf("ip rule del fwmark %d lookup %d", mark, mark), 5*time.Second, false) //nolint
		util.Exec(fmt.Sprintf("ip route flush table %d", mark), 5*time.Second, false)               //nolint
	}
}

// marksInRange extracts the fwmarks in [from, to) from "ip rule show" output.
func marksInRange(rules string, from, to int) []int {
	var out []int
	for _, line := range strings.Split(rules, "\n") {
		fields := strings.Fields(line)
		for i := 0; i+1 < len(fields); i++ {
			if fields[i] != "fwmark" {
				continue
			}
			mark, err := strconv.ParseInt(fields[i+1], 0, 64)
			if err == nil && int(mark) >= from && int(mark) < to {
				out = append(out, int(mark))
			}
		}
	}
	return out
}

// applyXray installs the routes of client exits and the mirrored PBR rules.
// applied are the rules being applied to the kernel.
func (m *Manager) applyXray(applied []Rule) {
	if m.xrayClients == nil {
		return
	}
	run := func(cmd string) {
		if _, err := util.Exec(cmd, 10*time.Second, true); err != nil {
			log.Printf("firewall: xray: %v", err)
		}
	}

	for _, rule := range m.clientExitRules() {
		if err := m.applyRoutingForRule(&rule); err != nil {
			// The gateway is missing: drop the traffic, do not let it out directly.
			log.Printf("firewall: %s: %v — traffic is dropped", rule.Name, err)
			mark := *rule.Fwmark
			run(fmt.Sprintf("ip route replace blackhole default metric 1000 table %d", mark))
			if !m.ipRuleExists(mark) {
				run(fmt.Sprintf("ip rule add fwmark %d lookup %d priority 950", mark, mark))
			}
		}
	}

	run("iptables-nft -t mangle -N FIREWALL_XRAY 2>/dev/null || true")
	run("iptables-nft -t mangle -F FIREWALL_XRAY")
	run("iptables-nft -t mangle -C OUTPUT " + xrayOutputMatch + " 2>/dev/null || iptables-nft -t mangle -A OUTPUT " + xrayOutputMatch)
	run("iptables-nft -t nat -N FIREWALL_XRAY_NAT 2>/dev/null || true")
	run("iptables-nft -t nat -F FIREWALL_XRAY_NAT")
	run("iptables-nft -t nat -C POSTROUTING -j FIREWALL_XRAY_NAT 2>/dev/null || iptables-nft -t nat -A POSTROUTING -j FIREWALL_XRAY_NAT")

	byClient := map[string]int{} // interface value → mark of that client
	for _, c := range m.clients() {
		if c.Rules && c.Mark != 0 {
			byClient["xray:"+c.ID] = c.Mark
		}
	}
	if len(byClient) == 0 {
		return
	}
	for _, rule := range applied {
		commands, err := m.mirrorCommands(&rule, byClient)
		if err != nil {
			log.Printf("firewall: xray: rule %q: %v", rule.Name, err)
			continue
		}
		for _, cmd := range commands {
			run(cmd)
		}
	}
}

// mirrorCommands repeats one rule for VLESS clients. It returns nothing for a
// rule that cannot concern them: they have no source address and no interface.
func (m *Manager) mirrorCommands(rule *Rule, byClient map[string]int) ([]string, error) {
	if rule.RuleType == "separator" || !rule.Enabled {
		return nil, nil
	}
	who := ""
	switch {
	case isXrayInterface(rule.Interface):
		if rule.Interface != "xray" {
			mark, ok := byClient[rule.Interface]
			if !ok {
				return nil, nil
			}
			who = fmt.Sprintf(" -m mark --mark %d", mark)
		}
	case rule.Interface != "" && rule.Interface != "any":
		return nil, nil
	}
	if rule.Source.Type != "" && rule.Source.Type != "any" {
		return nil, nil
	}

	dstParts, err := m.buildMatchParts("dst", &rule.Destination)
	if err != nil {
		return nil, err
	}
	combos, err := m.buildPortCombinations(rule)
	if err != nil {
		return nil, err
	}

	pbr := isPBRRule(rule)
	target := "RETURN" // accept without a gateway: leave directly, skip later rules
	switch {
	case pbr:
		target = fmt.Sprintf("MARK --set-mark %d", *rule.Fwmark)
	case !strings.EqualFold(rule.Action, "accept"):
		target = "DROP"
	}

	var out []string
	add := func(chain, match, jump string) {
		out = append(out, fmt.Sprintf("iptables-nft -t mangle -A %s%s -j %s", chain, match, jump))
	}
	// iptables-nft silently drops a set match combined with a port match, so
	// those two go into separate chains (see applyRuleKernelSubchain).
	if anyComboHasPort(combos) && anyPartIsIpset(dstParts) {
		sub := "XR" + strings.ReplaceAll(rule.ID, "-", "")[:8]
		out = append(out, "iptables-nft -t mangle -N "+sub+" 2>/dev/null || true", "iptables-nft -t mangle -F "+sub)
		for _, combo := range combos {
			add(sub, buildPortFlags(combo), target)
		}
		add(sub, "", "RETURN")
		for _, part := range dstParts {
			add("FIREWALL_XRAY", who+" "+part, sub)
		}
	} else {
		for _, combo := range combos {
			for _, part := range dstParts {
				flags := buildMatchFlags(&Rule{}, combo, "", part)
				add("FIREWALL_XRAY", flags+who, target)
			}
		}
	}
	if pbr {
		// First match wins: stop once the mark was replaced.
		add("FIREWALL_XRAY", " -m mark ! --mark 0x10000/0xffff0000", "RETURN")
		// Re-marked after the source address was chosen.
		nat := fmt.Sprintf("iptables-nft -t nat -A FIREWALL_XRAY_NAT -m mark --mark %d -m addrtype --src-type LOCAL -j MASQUERADE", *rule.Fwmark)
		out = append(out, nat)
	}
	return out, nil
}
