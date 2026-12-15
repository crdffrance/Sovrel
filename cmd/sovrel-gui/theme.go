package main

import (
	"image/color"
	"sync/atomic"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
)

const (
	surfaceColor         fyne.ThemeColorName = "sovrelSurface"
	selectedSurfaceColor fyne.ThemeColorName = "sovrelSelectedSurface"
	heroSurfaceColor     fyne.ThemeColorName = "sovrelHero"
	mutedTextColor       fyne.ThemeColorName = "sovrelMutedText"
)

var quietControls atomic.Bool

type sovrelTheme struct{}

func rgb(value uint32) color.Color {
	return color.NRGBA{R: uint8(value >> 16), G: uint8(value >> 8), B: uint8(value), A: 255}
}

func (sovrelTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	if name == theme.ColorNamePressed && quietControls.Load() {
		return color.Transparent
	}
	if variant == theme.VariantDark {
		switch name {
		case theme.ColorNameBackground:
			return rgb(0x121a1c)
		case surfaceColor, theme.ColorNameOverlayBackground, theme.ColorNameMenuBackground:
			return rgb(0x1b2628)
		case theme.ColorNameButton:
			return rgb(0x273638)
		case theme.ColorNameInputBackground:
			return rgb(0x152022)
		case theme.ColorNameForeground:
			return rgb(0xeaf3f1)
		case mutedTextColor, theme.ColorNamePlaceHolder, theme.ColorNameDisabled:
			return rgb(0xa6bab8)
		case theme.ColorNamePrimary, theme.ColorNameHyperlink, theme.ColorNameFocus:
			return rgb(0x81d8bf)
		case theme.ColorNameForegroundOnPrimary:
			return rgb(0x102e27)
		case theme.ColorNameSeparator, theme.ColorNameInputBorder:
			return rgb(0x36494b)
		case selectedSurfaceColor, theme.ColorNameSelection:
			return rgb(0x214039)
		case theme.ColorNameHover:
			return color.NRGBA{R: 130, G: 218, B: 192, A: 35}
		case theme.ColorNamePressed:
			return color.NRGBA{R: 130, G: 218, B: 192, A: 60}
		case theme.ColorNameShadow:
			return color.NRGBA{A: 72}
		case theme.ColorNameSuccess:
			return rgb(0x90dfae)
		case theme.ColorNameWarning:
			return rgb(0xf6c776)
		case theme.ColorNameError:
			return rgb(0xffa4a8)
		}
	} else {
		switch name {
		case theme.ColorNameBackground:
			return rgb(0xf0f4f3)
		case surfaceColor, theme.ColorNameOverlayBackground, theme.ColorNameMenuBackground:
			return rgb(0xffffff)
		case theme.ColorNameButton, theme.ColorNameInputBackground:
			return rgb(0xf4f7f6)
		case theme.ColorNameForeground:
			return rgb(0x172b2b)
		case mutedTextColor, theme.ColorNamePlaceHolder, theme.ColorNameDisabled:
			return rgb(0x506969)
		case theme.ColorNamePrimary, theme.ColorNameHyperlink, theme.ColorNameFocus:
			return rgb(0x086951)
		case theme.ColorNameForegroundOnPrimary:
			return rgb(0xffffff)
		case theme.ColorNameSeparator, theme.ColorNameInputBorder:
			return rgb(0xd5e1df)
		case selectedSurfaceColor, theme.ColorNameSelection:
			return rgb(0xdff1ea)
		case theme.ColorNameHover:
			return color.NRGBA{R: 8, G: 105, B: 81, A: 24}
		case theme.ColorNamePressed:
			return color.NRGBA{R: 8, G: 105, B: 81, A: 44}
		case theme.ColorNameShadow:
			return color.NRGBA{R: 22, G: 55, B: 51, A: 29}
		case theme.ColorNameSuccess:
			return rgb(0x216943)
		case theme.ColorNameWarning:
			return rgb(0x865512)
		case theme.ColorNameError:
			return rgb(0xa13a43)
		}
	}
	if name == heroSurfaceColor {
		return rgb(0x123b35)
	}
	return theme.DefaultTheme().Color(name, variant)
}

func (sovrelTheme) Font(style fyne.TextStyle) fyne.Resource { return theme.DefaultTheme().Font(style) }
func (sovrelTheme) Icon(name fyne.ThemeIconName) fyne.Resource {
	return theme.DefaultTheme().Icon(name)
}

func (sovrelTheme) Size(name fyne.ThemeSizeName) float32 {
	switch name {
	case theme.SizeNameHeadingText:
		return 30
	case theme.SizeNameSubHeadingText:
		return 19
	case theme.SizeNameCaptionText:
		return 12
	case theme.SizeNamePadding:
		return 6
	case theme.SizeNameButtonRadius, theme.SizeNameInputRadius, theme.SizeNameSelectionRadius:
		return 8
	case theme.SizeNameDialogRadius, theme.SizeNamePopupRadius:
		return 16
	}
	return theme.DefaultTheme().Size(name)
}

// heroTheme supplies readable text and buttons over the plan's dark surface
// in both appearances.
type heroTheme struct{ sovrelTheme }

func (heroTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	if name == theme.ColorNamePressed && quietControls.Load() {
		return color.Transparent
	}
	switch name {
	case theme.ColorNameForeground:
		return rgb(0xf1faf7)
	case mutedTextColor:
		return rgb(0xb9d8d0)
	case theme.ColorNamePrimary, theme.ColorNameFocus:
		return rgb(0x9de5c9)
	case theme.ColorNameForegroundOnPrimary:
		return rgb(0x13382e)
	case theme.ColorNameButton, theme.ColorNameDisabledButton:
		return rgb(0x28514a)
	case theme.ColorNameDisabled:
		return rgb(0xb2cec7)
	case theme.ColorNameHover:
		return color.NRGBA{R: 240, G: 255, B: 251, A: 43}
	case theme.ColorNamePressed:
		return color.NRGBA{R: 240, G: 255, B: 251, A: 62}
	}
	return sovrelTheme{}.Color(name, variant)
}

type labelTheme struct {
	fyne.Theme
	textColor fyne.ThemeColorName
}

func (t labelTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	if name == theme.ColorNameForeground {
		name = t.textColor
	}
	return fyne.CurrentApp().Settings().Theme().Color(name, variant)
}
