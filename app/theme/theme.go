package theme

import (
	"time"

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

// Spacing scale (4pt grid) from docs/design/DESIGN-SYSTEM.md.
const (
	Space1  float32 = 4
	Space2  float32 = 8
	Space3  float32 = 12
	Space4  float32 = 16
	Space5  float32 = 20
	Space6  float32 = 24
	Space8  float32 = 32
	Space12 float32 = 48
)

// Shape radius tokens from docs/design/DESIGN-SYSTEM.md.
const (
	RadiusList       float32 = 8
	RadiusButton     float32 = 10
	RadiusResult     float32 = 12
	RadiusCode       float32 = 14
	RadiusApproval   float32 = 16
	RadiusUserBubble float32 = 17
	RadiusComposer   float32 = 22
	RadiusPill       float32 = 999
)

// Layout dimensions from docs/design/UI-SPEC.md.
const (
	ToolbarHeight    float32 = 46
	SidebarDefaultW  float32 = 256
	SidebarMinW      float32 = 220
	SidebarMaxW      float32 = 360
	InspectorWidth   float32 = 296
	ReadingMaxWidth  float32 = 736
	MidMinDockedW    float32 = 648
	ReadingGutter    float32 = 24
	ReadingGutterMin float32 = 16
)

// SemanticColors holds the 26 adaptive sRGB color tokens defined in
// docs/design/DESIGN-SYSTEM.md, created once via s.LightDark so MyGo tracks
// light/dark appearance switches without rebuilding views.
type SemanticColors struct {
	SurfaceCanvas   s.Color
	SurfaceSidebar  s.Color
	SurfaceGroup    s.Color
	SurfaceHover    s.Color
	SurfaceSelected s.Color
	SurfacePressed  s.Color

	TextPrimary   s.Color
	TextSecondary s.Color
	TextMuted     s.Color

	BorderSubtle  s.Color
	BorderControl s.Color

	ActionPrimary   s.Color
	ActionHover     s.Color
	ActionPressed   s.Color
	ActionOnPrimary s.Color

	MessageUser   s.Color
	MessageOnUser s.Color

	StatusSuccess   s.Color
	StatusInfo      s.Color
	StatusWarning   s.Color
	StatusWarningBg s.Color
	StatusDanger    s.Color
	StatusDangerBg  s.Color

	FocusRing s.Color

	CodeKeyword s.Color
	CodeNumber  s.Color

	OverlayBackdrop s.Color
	OverlayShadow   s.Color
}

// Colors is the single global set of Sparrow semantic colors.
var Colors = SemanticColors{
	SurfaceCanvas:   s.LightDark(s.Hex("#FFFFFF"), s.Hex("#1C1D1E")),
	SurfaceSidebar:  s.LightDark(s.Hex("#F4F5F5"), s.Hex("#242627")),
	SurfaceGroup:    s.LightDark(s.Hex("#F6F7F7"), s.Hex("#27292A")),
	SurfaceHover:    s.LightDark(s.Hex("#EDF0EF"), s.Hex("#303334")),
	SurfaceSelected: s.LightDark(s.Hex("#E5E8E7"), s.Hex("#383C3C")),
	SurfacePressed:  s.LightDark(s.Hex("#DCE1DF"), s.Hex("#424748")),

	TextPrimary:   s.LightDark(s.Hex("#202325"), s.Hex("#F0F1F1")),
	TextSecondary: s.LightDark(s.Hex("#35393C"), s.Hex("#DCDFE0")),
	TextMuted:     s.LightDark(s.Hex("#60676A"), s.Hex("#A8AEB2")),

	BorderSubtle:  s.LightDark(s.Hex("#E6E8E8"), s.Hex("#373B3C")),
	BorderControl: s.LightDark(s.Hex("#777E80"), s.Hex("#838B90")),

	ActionPrimary:   s.LightDark(s.Hex("#268358"), s.Hex("#78DDA4")),
	ActionHover:     s.LightDark(s.Hex("#20774F"), s.Hex("#8AE6B3")),
	ActionPressed:   s.LightDark(s.Hex("#19643F"), s.Hex("#60C68F")),
	ActionOnPrimary: s.LightDark(s.Hex("#FFFFFF"), s.Hex("#0A3622")),

	MessageUser:   s.LightDark(s.Hex("#E1F3E8"), s.Hex("#213E31")),
	MessageOnUser: s.LightDark(s.Hex("#193D29"), s.Hex("#D9F5E4")),

	StatusSuccess:   s.LightDark(s.Hex("#206F48"), s.Hex("#79D9A5")),
	StatusInfo:      s.LightDark(s.Hex("#245C9C"), s.Hex("#84BDF8")),
	StatusWarning:   s.LightDark(s.Hex("#96550A"), s.Hex("#F9BD6A")),
	StatusWarningBg: s.LightDark(s.Hex("#F8E9CF"), s.Hex("#503B20")),
	StatusDanger:    s.LightDark(s.Hex("#A52D32"), s.Hex("#FF9993")),
	StatusDangerBg:  s.LightDark(s.Hex("#FDECEB"), s.Hex("#482729")),

	FocusRing: s.LightDark(s.Hex("#1664B4"), s.Hex("#8BC7FF")),

	CodeKeyword: s.LightDark(s.Hex("#883588"), s.Hex("#E5A2E9")),
	CodeNumber:  s.LightDark(s.Hex("#976311"), s.Hex("#E1BC73")),

	OverlayBackdrop: s.LightDark(s.RGBA(0, 0, 0, 0.20), s.RGBA(0, 0, 0, 0.45)),
	OverlayShadow:   s.LightDark(s.RGBA(0, 0, 0, 0.08), s.RGBA(0, 0, 0, 0.24)),
}

// Typography tokens (9 levels from docs/design/DESIGN-SYSTEM.md §02).
// LineHeight uses multipliers so text scales cleanly when zoomed.
var (
	TypeDisplay      = s.Of(s.FontSize(29), s.LineHeight(float32(38)/29), s.FontWeight(s.Semibold), s.TextColor(Colors.TextPrimary))
	TypeTitle        = s.Of(s.FontSize(17), s.LineHeight(float32(25)/17), s.FontWeight(s.Semibold), s.TextColor(Colors.TextPrimary))
	TypeSection      = s.Of(s.FontSize(16), s.LineHeight(float32(24)/16), s.FontWeight(s.Semibold), s.TextColor(Colors.TextPrimary))
	TypeBody         = s.Of(s.FontSize(15.5), s.LineHeight(float32(25)/15.5), s.FontWeight(s.Regular), s.TextColor(Colors.TextPrimary))
	TypeInput        = s.Of(s.FontSize(15), s.LineHeight(float32(22)/15), s.FontWeight(s.Regular), s.TextColor(Colors.TextPrimary))
	TypeLabel        = s.Of(s.FontSize(14), s.LineHeight(float32(20)/14), s.FontWeight(s.Medium), s.TextColor(Colors.TextPrimary))
	TypeMeta         = s.Of(s.FontSize(13), s.LineHeight(float32(18)/13), s.FontWeight(s.Regular), s.TextColor(Colors.TextMuted))
	TypeMetaSelected = s.Of(s.FontSize(13), s.LineHeight(float32(18)/13), s.FontWeight(s.Medium), s.TextColor(Colors.TextPrimary))
	TypeCaption      = s.Of(s.FontSize(12), s.LineHeight(float32(17)/12), s.FontWeight(s.Regular), s.TextColor(Colors.TextMuted))
	TypeMono         = s.Of(s.FontSize(14), s.LineHeight(float32(24)/14), s.Font("Menlo"), s.TextColor(Colors.TextPrimary))
	TypeMonoSmall    = s.Of(s.FontSize(13), s.LineHeight(float32(20)/13), s.Font("Menlo"), s.TextColor(Colors.TextPrimary))
	TabularNums      = s.FontFeatures("tnum")
)

// Motion & interaction helpers (docs/design/DESIGN-SYSTEM.md §06–07).
var (
	HoverTransition = ui.Animate(&ui.Transition{
		Colors:    true,
		Opacity:   true,
		Animation: ui.Animation{Duration: 100 * time.Millisecond},
	})
	FocusRingStyle = s.FocusVisible(
		s.Shadow(
			s.BoxShadow{Spread: 2, Color: Colors.SurfaceCanvas},
			s.BoxShadow{Spread: 4, Color: Colors.FocusRing},
		),
	)
	OverlayPanelStyle = s.Of(
		s.Background(Colors.SurfaceCanvas),
		s.BorderWidth(1),
		s.BorderColor(Colors.BorderSubtle),
		s.Shadow(s.BoxShadow{Y: 4, Blur: 16, Color: Colors.OverlayShadow}),
	)
)

// Reusable control style bundles (docs/design/DESIGN-SYSTEM.md §04).
var (
	BtnPrimary = s.Of(
		s.MinHeight(32),
		s.Padding(0, Space3),
		s.Gap(Space2),
		s.Radius(RadiusButton),
		s.Background(Colors.ActionPrimary),
		s.TextColor(Colors.ActionOnPrimary),
		s.FontSize(14),
		s.FontWeight(s.Medium),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(Colors.ActionHover)),
		s.Pressed(s.Background(Colors.ActionPressed)),
		s.Disabled(s.Background(Colors.SurfaceSelected), s.TextColor(Colors.TextMuted), s.Cursor(s.CursorDefault)),
		FocusRingStyle,
		HoverTransition,
	)

	BtnSecondary = s.Of(
		s.MinHeight(32),
		s.Padding(0, Space3),
		s.Gap(Space2),
		s.Radius(RadiusButton),
		s.Background(Colors.SurfaceGroup),
		s.BorderWidth(1),
		s.BorderColor(Colors.BorderSubtle),
		s.TextColor(Colors.TextSecondary),
		s.FontSize(14),
		s.FontWeight(s.Medium),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(Colors.SurfaceHover), s.BorderColor(Colors.BorderControl)),
		s.Pressed(s.Background(Colors.SurfacePressed), s.TextColor(Colors.TextPrimary)),
		s.Disabled(s.Background(Colors.SurfaceSelected), s.TextColor(Colors.TextMuted), s.BorderColor(Colors.BorderSubtle), s.Cursor(s.CursorDefault)),
		FocusRingStyle,
		HoverTransition,
	)

	BtnGhost = s.Of(
		s.MinHeight(32),
		s.Padding(0, Space2),
		s.Gap(Space2),
		s.Radius(RadiusList),
		s.TextColor(Colors.TextSecondary),
		s.FontSize(14),
		s.FontWeight(s.Medium),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(Colors.SurfaceHover), s.TextColor(Colors.TextPrimary)),
		s.Pressed(s.Background(Colors.SurfacePressed), s.TextColor(Colors.TextPrimary)),
		s.Disabled(s.TextColor(Colors.TextMuted), s.Cursor(s.CursorDefault)),
		FocusRingStyle,
		HoverTransition,
	)

	BtnDanger = s.Of(
		s.MinHeight(32),
		s.Padding(0, Space3),
		s.Gap(Space2),
		s.Radius(RadiusButton),
		s.Background(Colors.SurfaceCanvas),
		s.BorderWidth(1),
		s.BorderColor(Colors.StatusDanger),
		s.TextColor(Colors.StatusDanger),
		s.FontSize(14),
		s.FontWeight(s.Medium),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(Colors.StatusDangerBg)),
		s.Pressed(s.Background(Colors.StatusDangerBg)),
		s.Disabled(s.Background(Colors.SurfaceSelected), s.BorderColor(Colors.BorderSubtle), s.TextColor(Colors.TextMuted), s.Cursor(s.CursorDefault)),
		FocusRingStyle,
		HoverTransition,
	)

	IconBtn = s.Of(
		s.Width(32),
		s.Height(32),
		s.MinWidth(28),
		s.MinHeight(28),
		s.Radius(RadiusList),
		s.TextColor(Colors.TextSecondary),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
		s.Hover(s.Background(Colors.SurfaceHover), s.TextColor(Colors.TextPrimary)),
		s.Pressed(s.Background(Colors.SurfacePressed), s.TextColor(Colors.TextPrimary)),
		s.Disabled(s.TextColor(Colors.TextMuted), s.Cursor(s.CursorDefault)),
		FocusRingStyle,
		HoverTransition,
	)

	IconBtnActive = s.Of(
		IconBtn,
		s.Background(Colors.SurfaceSelected),
		s.TextColor(Colors.TextPrimary),
	)

	NavRow = s.Of(
		s.Width(s.Fill),
		s.MinHeight(32),
		s.Padding(6, 10),
		s.Gap(Space2),
		s.Radius(RadiusList),
		s.Align(s.Center),
		s.TextColor(Colors.TextSecondary),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(Colors.SurfaceHover), s.TextColor(Colors.TextPrimary)),
		s.Pressed(s.Background(Colors.SurfacePressed), s.TextColor(Colors.TextPrimary)),
		FocusRingStyle,
		HoverTransition,
	)

	NavRowSelected = s.Of(
		NavRow,
		s.Background(Colors.SurfaceSelected),
		s.TextColor(Colors.TextPrimary),
		s.Hover(s.Background(Colors.SurfaceSelected)),
	)

	FieldStyle = s.Of(
		s.MinHeight(32),
		s.Padding(0, 10),
		s.Radius(RadiusList),
		s.BorderWidth(1),
		s.BorderColor(Colors.BorderControl),
		s.Background(Colors.SurfaceCanvas),
		s.TextColor(Colors.TextPrimary),
		FocusRingStyle,
	)

	ToolbarStyle = s.Of(
		s.NoShrink(true),
		s.Width(s.Fill),
		s.Height(ToolbarHeight),
		s.Padding(0, Space5),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(Space3),
		s.BorderWidth(0, 0, 1, 0),
		s.BorderColor(Colors.BorderSubtle),
		s.Background(Colors.SurfaceCanvas),
	)
)

// Backward-compatible tokens consumed by existing Settings, Chat, and Composer views.
// They now map onto Sparrow's semantic Colors so light/dark stays consistent
// without jarring unmigrated screens.
var (
	Page = s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Background(Colors.SurfaceCanvas))

	Sidebar = s.Of(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(Colors.SurfaceSidebar),
	)

	MainPanel = s.Of(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Padding(Space5),
		s.Gap(14),
		s.Background(Colors.SurfaceCanvas),
	)

	Card = s.Of(
		s.Padding(14),
		s.Gap(Space2),
		s.Radius(RadiusResult),
		s.BorderWidth(1),
		s.BorderColor(Colors.BorderSubtle),
		s.Background(Colors.SurfaceGroup),
	)

	Title    = TypeTitle
	Subtitle = s.Of(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(Colors.TextPrimary))
	Body     = s.Of(s.FontSize(14), s.LineHeight(float32(21)/14), s.TextColor(Colors.TextPrimary))
	Muted    = TypeMeta
	Mono     = TypeMonoSmall
	Rule     = s.Of(s.Height(1), s.Width(s.Fill), s.Background(Colors.BorderSubtle))

	UserBubble = s.Of(
		s.Padding(13, 18),
		s.Radius(RadiusUserBubble),
		s.Background(Colors.MessageUser),
		s.TextColor(Colors.MessageOnUser),
		s.MaxWidth(625),
		s.Gap(Space2),
	)
	AssistantWrap = s.Of(
		s.Width(s.Fill),
		s.MaxWidth(ReadingMaxWidth),
		s.Gap(6),
	)
	ThinkingCard = s.Of(
		s.Padding(8, 12),
		s.Radius(RadiusResult),
		s.Background(Colors.SurfaceGroup),
		s.BorderWidth(1),
		s.BorderColor(Colors.BorderSubtle),
		s.Gap(6),
		s.Width(s.Fill),
		s.MaxWidth(ReadingMaxWidth),
	)
	ToolCard = s.Of(
		s.Padding(10, 12),
		s.Radius(RadiusResult),
		s.Background(Colors.SurfaceGroup),
		s.BorderWidth(1),
		s.BorderColor(Colors.BorderSubtle),
		s.Gap(6),
		s.Width(s.Fill),
		s.MaxWidth(ReadingMaxWidth),
	)
	ApprovalCard = s.Of(
		s.Padding(18, 22),
		s.Radius(RadiusApproval),
		s.Background(Colors.SurfaceCanvas),
		s.BorderWidth(1.5),
		s.BorderColor(Colors.StatusWarning),
		s.Gap(Space3),
		s.Width(s.Fill),
		s.MaxWidth(ReadingMaxWidth),
	)
	BannerWarning = s.Of(
		s.Padding(8, 12),
		s.Radius(RadiusList),
		s.BorderWidth(1),
		s.BorderColor(Colors.StatusWarning),
		s.Background(Colors.StatusWarningBg),
		s.Gap(Space2),
		s.Width(s.Fill),
	)
	BannerError = s.Of(
		s.Padding(8, 12),
		s.Radius(RadiusList),
		s.BorderWidth(1),
		s.BorderColor(Colors.StatusDanger),
		s.Background(Colors.StatusDangerBg),
		s.Gap(6),
		s.Width(s.Fill),
	)
	NoticeCard = s.Of(
		s.Padding(8, 12),
		s.Radius(RadiusList),
		s.BorderWidth(1),
		s.BorderColor(Colors.BorderSubtle),
		s.Background(Colors.SurfaceGroup),
		s.Gap(6),
		s.Width(s.Fill),
		s.MaxWidth(ReadingMaxWidth),
	)
	CodeMono = TypeMonoSmall

	SidebarItem       = NavRow
	SidebarItemActive = NavRowSelected

	ComposerCard = s.Of(
		s.Width(s.Fill),
		s.Padding(Space3, Space4),
		s.Gap(Space2),
		s.Radius(RadiusComposer),
		s.BorderWidth(1),
		s.BorderColor(Colors.BorderSubtle),
		s.Background(Colors.SurfaceCanvas),
	)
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
