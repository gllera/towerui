package web

import (
	"fmt"
	"html/template"
)

// iconPaths are the inline stroke icons' shapes on a 24-unit grid, drawn in the text colour:
// "camera" marks a dataset's snapshots, "trash" its delete, "folder" and "drive" its kind (the
// folder dashed when not mounted), "screen" a VM's disk, "lock" and "unlock" an encrypted
// dataset's key (and "lock" a VM's locked disk), "scan-*" a pool's scan, "power" a VM that starts with Tower (and its panel's
// autostart line, and Tower's own power button), "pci" one with passthrough devices, "more" the
// button of a VM's panel, "copy" and "log" its Copy and QEMU log lines (and "edit" its XML line),
// "warn" a pool's fragmented free space (and why Tower cannot restart now); on the Shares tab
// "smb" (a window) and "nfs" (a prompt) a share's protocols, "edit" its Edit panel and "unshare"
// (the share glyph struck through) a flagged share's Unshare panel.
var iconPaths = map[string]string{
	"camera":     `<path d="M4 8h3.5L9.5 5h5L16.5 8H20v11H4z"/><circle cx="12" cy="13" r="3.2"/>`,
	"folder":     `<path d="M3 6.5A1.5 1.5 0 0 1 4.5 5h4l2 2.5h9A1.5 1.5 0 0 1 21 9v9.5a1.5 1.5 0 0 1-1.5 1.5h-15A1.5 1.5 0 0 1 3 18.5z"/>`,
	"drive":      `<ellipse cx="12" cy="6" rx="8" ry="3"/><path d="M4 6v12c0 1.7 3.6 3 8 3s8-1.3 8-3V6M4 12c0 1.7 3.6 3 8 3s8-1.3 8-3"/>`,
	"trash":      `<path d="M4 7h16M9.5 7V4h5v3M6 7l1 13h10l1-13M10 11v6M14 11v6"/>`,
	"screen":     `<rect x="3" y="4" width="18" height="12" rx="1.5"/><path d="M8 20h8M12 16v4"/>`,
	"lock":       `<rect x="5" y="11" width="14" height="9" rx="1.5"/><path d="M8 11V8a4 4 0 0 1 8 0v3"/>`,
	"unlock":     `<rect x="5" y="11" width="14" height="9" rx="1.5"/><path d="M8 11V8a4 4 0 0 1 7.6-1.7"/>`,
	"scan-ok":    `<circle cx="12" cy="12" r="9"/><path d="M8 12.5l2.7 2.7L16 9.5"/>`,
	"scan-bad":   `<circle cx="12" cy="12" r="9"/><path d="M12 7.5v5.5M12 16.5v.01"/>`,
	"scan-pause": `<circle cx="12" cy="12" r="9"/><path d="M10 9v6M14 9v6"/>`,
	"scan-idle":  `<circle cx="12" cy="12" r="9"/><path d="M8.5 12h7"/>`,
	"scan-run":   `<circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/>`,
	"power":      `<path d="M12 3v8M6.3 6.8a8 8 0 1 0 11.4 0"/>`,
	"warn":       `<path d="M12 4 2.5 20h19z"/><path d="M12 10v4.5M12 17v.01"/>`,
	"pci":        `<rect x="3" y="6" width="18" height="11" rx="1.5"/><path d="M7 17v3M11 17v3M15 17v3M7 10h6v3H7z"/>`,
	"smb":        `<rect x="3.5" y="4.5" width="17" height="15" rx="1.5"/><path d="M12 4.5v15M3.5 12h17"/>`,
	"nfs":        `<rect x="3" y="4.5" width="18" height="15" rx="1.5"/><path d="M7 10l3 2.5L7 15M12.5 15H17"/>`,
	"edit":       `<path d="M4 20h4L19 9l-4-4L4 16z"/><path d="M13.5 6.5l4 4"/>`,
	"more":       `<path d="M5 12h.01M12 12h.01M19 12h.01" stroke-width="3"/>`,
	"copy":       `<rect x="8.5" y="8.5" width="11.5" height="11.5" rx="1.5"/><path d="M15.5 8.5V5.5A1.5 1.5 0 0 0 14 4H5.5A1.5 1.5 0 0 0 4 5.5V14a1.5 1.5 0 0 0 1.5 1.5h3"/>`,
	"log":        `<path d="M6 3.5h8.5L19 8v12.5H6z"/><path d="M14.5 3.5V8H19M9 12h7M9 15.5h7"/>`,
	"unshare":    `<circle cx="18" cy="5" r="2.5"/><circle cx="6" cy="12" r="2.5"/><circle cx="18" cy="19" r="2.5"/><path d="M8.2 10.8l7.6-4.6M8.2 13.2l7.6 4.6M3 3l18 18"/>`,
}

// icon is {{icon "name"}}: the named icon as an inline SVG, hidden from screen readers (its
// control or tip carries the words). A name the map does not have fails the render, so a typo
// cannot ship as a blank space.
func icon(name string) (template.HTML, error) {
	p, ok := iconPaths[name]
	if !ok {
		return "", fmt.Errorf("no icon %q", name)
	}
	return template.HTML(`<svg viewBox="0 0 24 24" aria-hidden="true" focusable="false">` + p + `</svg>`), nil
}
