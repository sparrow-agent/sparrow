package theme

import (
	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Mode represents the active appearance mode for Sparrow.
type Mode string

const (
	ModeSystem Mode = "system"
	ModeLight  Mode = "light"
	ModeDark   Mode = "dark"
)

// Tokens holds shared layout and typography styles bound to MyGo's adaptive Palette.
var (
	Page = s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Background(s.Palette.Background))

	Sidebar = s.Of(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Padding(16),
		s.Gap(12),
		s.Background(s.Palette.Surface),
	)

	MainPanel = s.Of(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Padding(20),
		s.Gap(14),
		s.Background(s.Palette.Background),
	)

	Card = s.Of(
		s.Padding(14),
		s.Gap(8),
		s.Radius(8),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
		s.Background(s.Palette.Surface),
	)

	Title    = s.Of(s.FontSize(20), s.FontWeight(s.Bold), s.TextColor(s.Palette.Text))
	Subtitle = s.Of(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
	Body     = s.Of(s.FontSize(13), s.TextColor(s.Palette.Text))
	Muted    = s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
	Mono     = s.Of(s.FontSize(12), s.Font("Menlo"), s.TextColor(s.Palette.Text))
	Rule     = s.Of(s.Height(1), s.Width(s.Fill), s.Background(s.Palette.Border))
)

// CurrentMode returns the current MyGo theme source mapped to Mode.
func CurrentMode() Mode {
	switch mygo.Theme.Source() {
	case mygo.ThemeLight:
		return ModeLight
	case mygo.ThemeDark:
		return ModeDark
	default:
		return ModeSystem
	}
}

// Apply updates MyGo's global theme source and records the selection in modeSig.
func Apply(mode Mode, modeSig *ui.Signal[Mode]) {
	switch mode {
	case ModeLight:
		mygo.Theme.SetSource(mygo.ThemeLight)
	case ModeDark:
		mygo.Theme.SetSource(mygo.ThemeDark)
	default:
		mode = ModeSystem
		mygo.Theme.SetSource(mygo.ThemeSystem)
	}
	if modeSig != nil {
		modeSig.Set(mode)
	}
}
