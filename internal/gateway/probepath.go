package gateway

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/JohnnyVBut/cascade/internal/util"
)

// HTTP probes are sent through their gateway the same way PBR traffic is: the
// socket gets a mark, and the mark selects a table whose default route is the
// gateway. PBR marks start at 1000; probe marks are far above them.
const (
	probeMarkBase     = 20000
	probeRulePriority = 500
)

// probePaths owns one mark, ip rule and routing table per probed gateway.
type probePaths struct {
	mu      sync.Mutex
	marks   map[string]int
	next    int
	flushed bool
	exec    func(cmd string) (string, error)
}

func newProbePaths() *probePaths {
	return &probePaths{
		marks: map[string]int{},
		next:  probeMarkBase,
		exec: func(cmd string) (string, error) {
			return util.Exec(cmd, 5*time.Second, false)
		},
	}
}

// prepare (re)installs the path for gw and returns its mark. It runs before
// every probe because the route disappears when the interface is recreated.
func (p *probePaths) prepare(gw Gateway, stopped <-chan struct{}) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	// A probe that was in flight while monitoring stopped must not re-add rules.
	select {
	case <-stopped:
		return 0, errors.New("monitoring stopped")
	default:
	}
	p.flushStale()

	mark, ok := p.marks[gw.ID]
	if !ok {
		mark = p.next
		p.next++
		p.marks[gw.ID] = mark
	}
	if _, err := p.exec(util.DefaultRouteCmd(gw.Interface, gw.GatewayIP, mark)); err != nil {
		return 0, fmt.Errorf("route through %s: %w", gw.Interface, err)
	}
	rules, err := p.exec("ip rule show")
	if err != nil {
		return 0, fmt.Errorf("ip rule show: %w", err)
	}
	if !strings.Contains(rules, fmt.Sprintf("fwmark 0x%x lookup %d", mark, mark)) {
		cmd := fmt.Sprintf("ip rule add fwmark %d lookup %d priority %d", mark, mark, probeRulePriority)
		if _, err := p.exec(cmd); err != nil {
			return 0, fmt.Errorf("ip rule add: %w", err)
		}
	}
	return mark, nil
}

// release removes the path of a gateway that is no longer probed.
func (p *probePaths) release(gatewayID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	mark, ok := p.marks[gatewayID]
	if !ok {
		return
	}
	delete(p.marks, gatewayID)
	p.exec(fmt.Sprintf("ip rule del fwmark %d lookup %d priority %d", mark, mark, probeRulePriority)) //nolint:errcheck
	p.exec(fmt.Sprintf("ip route flush table %d", mark))                                              //nolint:errcheck
}

// flushStale removes rules left by a previous run of Cascade, whose marks may
// now belong to other gateways. Only rules in our own mark range are touched.
func (p *probePaths) flushStale() {
	if p.flushed {
		return
	}
	p.flushed = true
	rules, err := p.exec("ip rule show")
	if err != nil {
		return
	}
	for _, line := range strings.Split(rules, "\n") {
		var priority, mark, table int
		n, _ := fmt.Sscanf(strings.TrimSpace(line), "%d: from all fwmark 0x%x lookup %d", &priority, &mark, &table)
		if n != 3 || priority != probeRulePriority || mark < probeMarkBase || mark != table {
			continue
		}
		p.exec(fmt.Sprintf("ip rule del fwmark %d lookup %d priority %d", mark, table, priority)) //nolint:errcheck
		p.exec(fmt.Sprintf("ip route flush table %d", table))                                     //nolint:errcheck
	}
}
