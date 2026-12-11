package main

import (
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

type surfaceBackground struct {
	widget.BaseWidget
	fill   fyne.ThemeColorName
	radius float32
	border bool
}

type surfaceRenderer struct {
	fyne.WidgetRenderer
	owner *surfaceBackground
	shape *canvas.Rectangle
}

func (s *surfaceBackground) CreateRenderer() fyne.WidgetRenderer {
	box := canvas.NewRectangle(color.Transparent)
	box.CornerRadius = s.radius
	if s.border {
		box.StrokeWidth = 1
	}
	renderer := &surfaceRenderer{widget.NewSimpleRenderer(box), s, box}
	renderer.Refresh()
	return renderer
}

func (r *surfaceRenderer) Refresh() {
	r.shape.FillColor = theme.Color(r.owner.fill)
	if r.owner.border {
		r.shape.StrokeColor = theme.Color(theme.ColorNameSeparator)
	}
	r.WidgetRenderer.Refresh()
}

func inset(content fyne.CanvasObject, vertical, horizontal float32) *fyne.Container {
	return container.New(layout.NewCustomPaddedLayout(vertical, vertical, horizontal, horizontal), content)
}

func surface(content fyne.CanvasObject, fill fyne.ThemeColorName, radius float32, border bool) *fyne.Container {
	background := &surfaceBackground{fill: fill, radius: radius, border: border}
	background.ExtendBaseWidget(background)
	return container.NewStack(background, content)
}

func card(content fyne.CanvasObject) *fyne.Container {
	return surface(inset(content, 14, 16), surfaceColor, 14, true)
}

func accentLabel(label *widget.Label, colorName fyne.ThemeColorName) *container.ThemeOverride {
	return container.NewThemeOverride(label, labelTheme{Theme: sovrelTheme{}, textColor: colorName})
}

func outcomeColor(outcome string, normal fyne.ThemeColorName) fyne.ThemeColorName {
	if outcome == needsAttentionOutcome {
		return theme.ColorNameError
	}
	return normal
}

type outcomeLabel struct {
	*widget.Label
	view   *container.ThemeOverride
	normal fyne.ThemeColorName
}

func newOutcomeLabel(label *widget.Label, normal fyne.ThemeColorName) *outcomeLabel {
	return &outcomeLabel{Label: label, view: accentLabel(label, normal), normal: normal}
}

func (l *outcomeLabel) SetText(text string) {
	l.setOutcome(text, "")
}

func (l *outcomeLabel) setOutcome(text, outcome string) {
	styling := l.view.Theme.(labelTheme)
	colorName := outcomeColor(outcome, l.normal)
	if styling.textColor != colorName {
		styling.textColor = colorName
		l.view.Theme = styling
		l.view.Refresh()
	}
	l.Label.SetText(text)
}

func caption(text string) *widget.Label {
	label := readout()
	label.SizeName = theme.SizeNameCaptionText
	label.SetText(text)
	return label
}

func iconTitle(icon fyne.Resource, label string) fyne.CanvasObject {
	return container.NewHBox(widget.NewIcon(icon), title(label))
}

type progressTrackLayout struct{}

func (progressTrackLayout) MinSize(objects []fyne.CanvasObject) fyne.Size {
	for _, object := range objects {
		if object.Visible() {
			return fyne.NewSize(0, 8)
		}
	}
	return fyne.Size{}
}

func (progressTrackLayout) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	for _, object := range objects {
		object.Resize(size)
	}
}

func progressTrack(bars ...fyne.CanvasObject) *fyne.Container {
	return container.New(progressTrackLayout{}, bars...)
}

type summaryRow struct {
	widget.BaseWidget
	primary   *outcomeLabel
	secondary *widget.Label
}

func newSummaryRow() *summaryRow {
	row := &summaryRow{primary: newOutcomeLabel(title(""), theme.ColorNameForeground), secondary: caption("")}
	for _, label := range []*widget.Label{row.primary.Label, row.secondary} {
		label.Wrapping = fyne.TextWrapOff
		label.Truncation = fyne.TextTruncateEllipsis
	}
	row.ExtendBaseWidget(row)
	return row
}

func (r *summaryRow) CreateRenderer() fyne.WidgetRenderer {
	details := container.NewVBox(r.primary.view, accentLabel(r.secondary, mutedTextColor))
	return widget.NewSimpleRenderer(inset(details, 1, 3))
}

func (r *summaryRow) set(primary, secondary string) {
	r.setOutcome(primary, secondary, "")
}

func (r *summaryRow) setOutcome(primary, secondary, outcome string) {
	r.primary.setOutcome(primary, outcome)
	r.secondary.SetText(secondary)
}
