package theme

import "github.com/egoist/mygo/ui"

// Embedded minimalist SVG icons parsed once at package initialization.
// All line icons use currentColor so ui.Icon automatically adapts to text color
// in both light and dark modes.
var (
	// IconBird is the placeholder Sparrow silhouette mark used in brand header and new-session hero.
	IconBird = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="currentColor"><path d="M21.5 6.8c-1.1.4-2.1.6-3 .6.8-.9 1.4-1.9 1.6-3-.9.5-2 .8-3.1.9-1.2-1.1-2.9-1.6-4.6-1.1-1.7.5-3 2-3.2 3.8-.1.4-.1.8 0 1.2-3.2-.2-6-1.6-8-4 .3 1.9 1.3 3.5 2.9 4.4-.7 0-1.4-.2-2-.5 0 1.7 1.1 3.3 2.7 3.9-.6.2-1.3.2-1.9.1.5 1.5 1.9 2.6 3.5 2.7-1.4 1.1-3.2 1.7-5 1.7-.4 0-.7 0-1.1-.1 1.8 1.2 4 1.9 6.3 1.9 7.3 0 11.4-6 11.4-11.3v-.5c.8-.6 1.5-1.3 2.1-2.1z"/></svg>`))

	IconSidebarToggle   = strokeSVG(`<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M9 4v16"/>`)
	IconInspectorToggle = strokeSVG(`<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M15 4v16"/>`)
	IconCompose         = strokeSVG(`<path d="M12 3H5a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2v-7"/><path d="M18.375 2.625a2.121 2.121 0 1 1 3 3L12 15l-4 1 1-4Z"/>`)
	IconSearch          = strokeSVG(`<circle cx="11" cy="11" r="7"/><path d="m20 20-3.5-3.5"/>`)
	IconInbox           = strokeSVG(`<path d="M22 12h-6l-2 3h-4l-2-3H2"/><path d="M5.45 5.11 2 12v6a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-6l-3.45-6.89A2 2 0 0 0 16.76 4H7.24a2 2 0 0 0-1.79 1.11Z"/>`)
	IconSettings        = strokeSVG(`<circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 0 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-4 0v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 0 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 0 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 0 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1Z"/>`)

	IconFolder         = strokeSVG(`<path d="M4 20h16a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.93a2 2 0 0 1-1.66-.9l-.82-1.2A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"/>`)
	IconFolderPlus     = strokeSVG(`<path d="M4 20h16a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.93a2 2 0 0 1-1.66-.9l-.82-1.2A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"/><path d="M12 10v6"/><path d="M9 13h6"/>`)
	IconPlus           = strokeSVG(`<path d="M12 5v14"/><path d="M5 12h14"/>`)
	IconClose          = strokeSVG(`<path d="M18 6 6 18"/><path d="m6 6 12 12"/>`)
	IconMoreHorizontal = strokeSVG(`<circle cx="5" cy="12" r="1.2" fill="currentColor"/><circle cx="12" cy="12" r="1.2" fill="currentColor"/><circle cx="19" cy="12" r="1.2" fill="currentColor"/>`)
	IconChevronRight   = strokeSVG(`<path d="m9 18 6-6-6-6"/>`)
	IconChevronDown    = strokeSVG(`<path d="m6 9 6 6 6-6"/>`)

	IconGitBranch = strokeSVG(`<line x1="6" y1="3" x2="6" y2="15"/><circle cx="18" cy="6" r="3"/><circle cx="6" cy="18" r="3"/><path d="M18 9a9 9 0 0 1-9 9"/>`)
	IconExport    = strokeSVG(`<path d="M4 12v8a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-8"/><polyline points="16 6 12 2 8 6"/><line x1="12" y1="2" x2="12" y2="15"/>`)
	IconCopy      = strokeSVG(`<rect x="9" y="9" width="13" height="13" rx="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/>`)
	IconCheck     = strokeSVG(`<path d="M20 6 9 17l-5-5"/>`)
	IconExpand    = strokeSVG(`<polyline points="15 3 21 3 21 9"/><polyline points="9 21 3 21 3 15"/><line x1="21" y1="3" x2="14" y2="10"/><line x1="3" y1="21" x2="10" y2="14"/>`)

	IconHand         = strokeSVG(`<path d="M18 11V6a2 2 0 0 0-4 0v0"/><path d="M14 10V4a2 2 0 0 0-4 0v2"/><path d="M10 10.5V6a2 2 0 0 0-4 0v8"/><path d="M18 8a2 2 0 1 1 4 0v6a8 8 0 0 1-8 8h-2c-2.8 0-4.5-.86-5.99-2.34l-3.6-3.6a2 2 0 0 1 2.83-2.82L7 15"/>`)
	IconShield       = strokeSVG(`<path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10Z"/>`)
	IconAlertCircle  = strokeSVG(`<circle cx="12" cy="12" r="10"/><line x1="12" y1="8" x2="12" y2="12"/><line x1="12" y1="16" x2="12.01" y2="16"/>`)
	IconTrash        = strokeSVG(`<path d="M3 6h18"/><path d="M19 6v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6"/><path d="M8 6V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2"/>`)
	IconLayers       = strokeSVG(`<polygon points="12 2 2 7 12 12 22 7 12 2"/><polyline points="2 17 12 22 22 17"/><polyline points="2 12 12 17 22 12"/>`)
	IconCheckCircle  = strokeSVG(`<circle cx="12" cy="12" r="10"/><path d="m9 12 2 2 4-4"/>`)
	IconArrowUpRight = strokeSVG(`<line x1="7" y1="17" x2="17" y2="7"/><polyline points="7 7 17 7 17 17"/>`)
	IconArrowUp      = strokeSVG(`<path d="m5 12 7-7 7 7"/><path d="M12 19V5"/>`)
	IconStop         = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="currentColor"><rect x="6" y="6" width="12" height="12" rx="2"/></svg>`))
	IconMinimize     = strokeSVG(`<path d="m4 14 6 0 0 6"/><path d="m20 10-6 0 0-6"/><path d="M14 10 21 3"/><path d="M3 21l7-7"/>`)
	IconTerminal     = strokeSVG(`<polyline points="4 17 10 11 4 5"/><line x1="12" y1="19" x2="20" y2="19"/>`)
	IconDiag         = strokeSVG(`<path d="M22 12h-4l-3 9L9 3l-3 9H2"/>`)
)

func strokeSVG(inner string) *ui.SVG {
	return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round">` + inner + `</svg>`))
}
