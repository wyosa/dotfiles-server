package main

import (
	"context"
	"strings"
)

// View router. A view is addressed by a short path, used in callback data as
// "v:<path>". Segments are separated by "/" and may carry one parameter after
// a colon: "menu", "stats:24h", "docker/c:3f2a9c1b7e44", "svc/u:nginx.service/logs:50".
// Every "/" is one navigation level, so Back goes to the path without its
// last segment (single-segment views go back to the menu).
//
// Each message has a root: the /start panel's root is the menu; a window
// opened by a typed command is rooted at that view. Back never leaves the
// root, and a window shows ✕ Close at its root instead of ☰ Menu.
//
// Adding a section = writing a render function and adding it to routes.

const rootPath = "menu"

type view struct {
	text string
	rows [][]InlineButton // the router appends the Back/Refresh row
}

type viewReq struct {
	path   string
	params []string // the parameter of each segment ("" when none)
	chat   Chat
	logs   bool // the viewer may read logs (always in the private chat; admins in groups)
}

// param returns the parameter of segment i.
func (r viewReq) param(i int) string {
	if i < len(r.params) {
		return r.params[i]
	}
	return ""
}

type route struct {
	render    func(d *daemon, ctx context.Context, r viewReq) view
	refresh   bool // show ↻ Refresh
	joinNav   bool // put the nav buttons next to a lone last button (menu: ↯ Reboot · ↻ Refresh)
	adminOnly bool // logs: admins only in groups
	slow      bool // may take long: answer the tap before rendering
}

var routes map[string]route

func init() { // in init: views call d.render, which reads routes
	routes = map[string]route{
		"menu":          {render: (*daemon).viewMenu, refresh: true, joinNav: true},
		"status":        {render: (*daemon).viewStatus, refresh: true},
		"stats":         {render: (*daemon).viewStats, refresh: true},
		"top":           {render: (*daemon).viewTop, refresh: true},
		"docker":        {render: (*daemon).viewDocker, refresh: true},
		"docker/c":      {render: (*daemon).viewContainer, refresh: true},
		"docker/c/logs": {render: (*daemon).viewContainerLogs, refresh: true, adminOnly: true},
		"svc":           {render: (*daemon).viewServices, refresh: true},
		"svc/u":         {render: (*daemon).viewUnit, refresh: true},
		"svc/u/logs":    {render: (*daemon).viewUnitLogs, refresh: true, adminOnly: true},
		"updates":       {render: (*daemon).viewUpdates, refresh: true, slow: true},
		"backup":        {render: (*daemon).viewBackup, refresh: true, slow: true},
		"bans":          {render: (*daemon).viewBans, refresh: true},
		"help":          {render: (*daemon).viewHelp},
	}
}

// parsePath splits a path into its route key and segment parameters.
func parsePath(path string) (string, []string, bool) {
	if path == "" {
		return "", nil, false
	}
	segs := strings.Split(path, "/")
	names := make([]string, len(segs))
	params := make([]string, len(segs))
	for i, seg := range segs {
		name, param, _ := strings.Cut(seg, ":")
		if name == "" {
			return "", nil, false
		}
		names[i], params[i] = name, param
	}
	return strings.Join(names, "/"), params, true
}

// parentPath is where Back leads; "" for the menu.
func parentPath(path string) string {
	if path == rootPath || path == "" {
		return ""
	}
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		return path[:i]
	}
	return rootPath
}

// navData is the callback data for opening path, or "" if it is too long.
func navData(path string) string {
	data := "v:" + path
	if len(data) > callbackMaxLen {
		return ""
	}
	return data
}

// navButton returns a button to path, or ok=false if the path doesn't fit.
func navButton(text, path string) (InlineButton, bool) {
	data := navData(path)
	return button(text, data), data != ""
}

// sameLevel: two paths of the same view, e.g. "stats:24h" and "stats:7d".
func sameLevel(a, b string) bool {
	ka, _, ok1 := parsePath(a)
	kb, _, ok2 := parsePath(b)
	return ok1 && ok2 && ka == kb && strings.Count(a, "/") == strings.Count(b, "/")
}

// within reports whether path is the root or below it.
func within(path, root string) bool {
	return path == root || sameLevel(path, root) || strings.HasPrefix(path, root+"/")
}

// navRow is Back (or ✕ Close at a window's root) and Refresh.
func navRow(path, root string, refresh bool) []InlineButton {
	var nav []InlineButton
	switch {
	case root == rootPath || root == "":
		if parent := parentPath(path); parent != "" {
			label := "← Back"
			if parent == rootPath {
				label = "☰ Menu"
			}
			if b, ok := navButton(label, parent); ok {
				nav = append(nav, b)
			}
		}
	case within(path, root) && sameLevel(path, root):
		nav = append(nav, button("✕ Close", "x"))
	default:
		parent := parentPath(path)
		if parent == "" || !within(parent, root) {
			parent = root
		}
		if b, ok := navButton("← Back", parent); ok {
			nav = append(nav, b)
		}
	}
	if refresh {
		if b, ok := navButton("↻ Refresh", path); ok {
			nav = append(nav, b)
		}
	}
	return nav
}

// routeFor returns the route of path.
func routeFor(path string) (route, bool) {
	key, _, ok := parsePath(path)
	if !ok {
		return route{}, false
	}
	rt, ok := routes[key]
	return rt, ok
}

// render builds the message for path inside a message rooted at root: the
// view's text and buttons plus the navigation row. ok is false for unknown
// paths.
func (d *daemon) render(ctx context.Context, path, root string, w viewer) (string, *InlineKeyboard, bool) {
	key, params, ok := parsePath(path)
	if !ok {
		return "", nil, false
	}
	rt, ok := routes[key]
	if !ok {
		return "", nil, false
	}
	req := viewReq{path: path, params: params, chat: w.chat, logs: d.canSeeLogs(w.chat, w.user)}
	var v view
	if rt.adminOnly && !req.logs {
		v = view{text: "⊘ Only admins can read logs here."}
	} else {
		v = rt.render(d, ctx, req)
	}
	nav := navRow(path, root, rt.refresh)
	rows := v.rows
	if n := len(rows); rt.joinNav && n > 0 && len(rows[n-1]) == 1 {
		rows[n-1] = append(rows[n-1], nav...)
		nav = nil
	}
	return v.text, keyboard(append(rows, nav)...), true
}
