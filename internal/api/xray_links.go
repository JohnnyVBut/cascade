// xray_links.go — HTTP handlers for VLESS links between servers.
//
// Routes (all admin only, registered with the /api/xray group):
//
//	GET    /api/xray/links                  ← links and link process status
//	POST   /api/xray/links                  ← create a listening or dialing half
//	PATCH  /api/xray/links/:id              ← enable / disable
//	DELETE /api/xray/links/:id
//	GET    /api/xray/links/:id/peer-params  ← what the other server needs (secrets)
//	GET    /api/xray/links/logs
//
// Pairing two servers is done by the browser: it creates the listening half on
// one, reads peer-params and creates the dialing half on the other.
package api

import (
	"context"
	"fmt"
	"net"
	"time"

	"github.com/gofiber/fiber/v2"

	"github.com/JohnnyVBut/cascade/internal/xray"
)

func registerXrayLinks(g fiber.Router) {
	g.Get("/links", getXrayLinks)
	g.Post("/links", createXrayLink)
	g.Get("/links/logs", getXrayLinkLogs)
	g.Patch("/links/:id", updateXrayLink)
	g.Delete("/links/:id", deleteXrayLink)
	g.Get("/links/:id/peer-params", getXrayLinkPeerParams)
}

type xrayLinkView struct {
	xray.Link
	Interface      string `json:"interface"` // only when the link sends
	GatewayAddress string `json:"gatewayAddress"`
	InterfaceUp    bool   `json:"interfaceUp"`
}

func viewLink(l xray.Link) xrayLinkView {
	v := xrayLinkView{Link: l}
	if l.Send {
		v.Interface, v.GatewayAddress = l.Interface(), l.GatewayAddress()
		if i, err := net.InterfaceByName(v.Interface); err == nil {
			v.InterfaceUp = i.Flags&net.FlagUp != 0
		}
	}
	return v
}

// checkPortFree rejects a port another program listens on. Xray's config test
// does not bind, and a process that fails to bind takes every link down.
func checkPortFree(port int) error {
	if port < 1 || port > 65535 {
		return nil // reported by the link's own validation
	}
	var lc net.ListenConfig
	lc.SetMultipathTCP(false)
	l, err := lc.Listen(context.Background(), "tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return fmt.Errorf("port %d is already in use on this server", port)
	}
	return l.Close()
}

// reloadXrayLinks applies the stored links and waits for listening ports, so the
// status read right afterwards is not premature.
func reloadXrayLinks() error {
	if err := xray.ReloadLinks(); err != nil {
		return err
	}
	ports, err := xrayLinkPorts()
	if err != nil {
		return err
	}
	xray.Tunnels().WaitForPorts(xrayPortWait, ports...)
	return nil
}

func xrayLinkPorts() ([]int, error) {
	links, err := xray.ListLinks()
	if err != nil {
		return nil, err
	}
	var ports []int
	for _, l := range links {
		if l.Enabled && l.Mode == xray.LinkListen {
			ports = append(ports, l.Port)
		}
	}
	return ports, nil
}

func getXrayLinks(c *fiber.Ctx) error {
	links, err := xray.ListLinks()
	if err != nil {
		return fiber.NewError(fiber.StatusInternalServerError, err.Error())
	}
	ports, err := xrayLinkPorts()
	if err != nil {
		return fiber.NewError(fiber.StatusInternalServerError, err.Error())
	}
	views := make([]xrayLinkView, 0, len(links))
	for _, l := range links {
		views = append(views, viewLink(l))
	}
	return c.JSON(fiber.Map{"links": views, "status": xray.Tunnels().Status(ports...)})
}

func createXrayLink(c *fiber.Ctx) error {
	var body struct {
		Mode            string           `json:"mode"`
		Name            string           `json:"name"`
		Port            int              `json:"port"`
		ServerName      string           `json:"serverName"`
		Dest            string           `json:"dest"`
		Send            bool             `json:"send"`
		Accept          bool             `json:"accept"`
		AllowedNetworks []string         `json:"allowedNetworks"`
		Params          *xray.PeerParams `json:"params"` // mode "dial"
	}
	if err := c.BodyParser(&body); err != nil {
		return fiber.NewError(fiber.StatusBadRequest, "invalid request body")
	}

	xrayMu.Lock()
	defer xrayMu.Unlock()

	var link xray.Link
	switch body.Mode {
	case xray.LinkListen:
		var err error
		link, err = xray.NewListener(xray.Link{
			Name: body.Name, Enabled: true, Port: body.Port, ServerName: body.ServerName,
			Dest: body.Dest, Send: body.Send, Accept: body.Accept,
		})
		if err != nil {
			return fiber.NewError(fiber.StatusInternalServerError, err.Error())
		}
	case xray.LinkDial:
		if body.Params == nil {
			return fiber.NewError(fiber.StatusBadRequest, "params from the listening server are required")
		}
		// Directions come from the params, so that the two halves cannot disagree.
		link = xray.NewDialer(body.Name, *body.Params)
	default:
		return fiber.NewError(fiber.StatusBadRequest, `mode must be "listen" or "dial"`)
	}
	link.AllowedNetworks = body.AllowedNetworks
	if link.Mode == xray.LinkListen {
		if err := checkPortFree(link.Port); err != nil {
			return fiber.NewError(fiber.StatusBadRequest, err.Error())
		}
	}

	created, err := xray.CreateLink(link)
	if err != nil {
		return fiber.NewError(fiber.StatusBadRequest, err.Error())
	}
	if err := reloadXrayLinks(); err != nil {
		_ = xray.DeleteLink(created.ID)
		return fiber.NewError(fiber.StatusBadRequest, err.Error())
	}
	waitForLinkInterface(created)
	return c.Status(fiber.StatusCreated).JSON(fiber.Map{"link": viewLink(created)})
}

// waitForLinkInterface gives the interface time to come up, so that a gateway
// can be created on it right away.
func waitForLinkInterface(l xray.Link) {
	if !l.Send {
		return
	}
	for deadline := time.Now().Add(xrayPortWait); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if viewLink(l).InterfaceUp {
			return
		}
	}
}

func updateXrayLink(c *fiber.Ctx) error {
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := c.BodyParser(&body); err != nil || body.Enabled == nil {
		return fiber.NewError(fiber.StatusBadRequest, `body must be {"enabled": true|false}`)
	}

	xrayMu.Lock()
	defer xrayMu.Unlock()

	// Switching a listener on takes its port; while it is off nothing holds it.
	if l, err := xray.GetLink(c.Params("id")); err == nil && *body.Enabled && !l.Enabled && l.Mode == xray.LinkListen {
		if err := checkPortFree(l.Port); err != nil {
			return fiber.NewError(fiber.StatusBadRequest, err.Error())
		}
	}

	if err := xray.SetLinkEnabled(c.Params("id"), *body.Enabled); err != nil {
		return fiber.NewError(fiber.StatusNotFound, err.Error())
	}
	if err := reloadXrayLinks(); err != nil {
		_ = xray.SetLinkEnabled(c.Params("id"), !*body.Enabled)
		return fiber.NewError(fiber.StatusBadRequest, err.Error())
	}
	return getXrayLinks(c)
}

func deleteXrayLink(c *fiber.Ctx) error {
	xrayMu.Lock()
	defer xrayMu.Unlock()

	if err := xray.DeleteLink(c.Params("id")); err != nil {
		return fiber.NewError(fiber.StatusNotFound, err.Error())
	}
	if err := reloadXrayLinks(); err != nil {
		return fiber.NewError(fiber.StatusInternalServerError,
			"link deleted, but Xray still runs the old config: "+err.Error())
	}
	return c.SendStatus(fiber.StatusNoContent)
}

func getXrayLinkPeerParams(c *fiber.Ctx) error {
	l, err := xray.GetLink(c.Params("id"))
	if err != nil {
		return fiber.NewError(fiber.StatusNotFound, err.Error())
	}
	if l.Mode != xray.LinkListen {
		return fiber.NewError(fiber.StatusBadRequest, "only a listening link has parameters for the other server")
	}
	address := c.Query("address")
	if address == "" {
		return fiber.NewError(fiber.StatusBadRequest, "address of this server is required")
	}
	c.Set("Cache-Control", "no-store") // credentials
	return c.JSON(fiber.Map{"params": l.PeerParams(address)})
}

func getXrayLinkLogs(c *fiber.Ctx) error {
	return c.JSON(fiber.Map{"lines": xray.Tunnels().Logs()})
}
