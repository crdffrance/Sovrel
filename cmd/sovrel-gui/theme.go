package main

import (
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
)

// sovrelTheme keeps the desktop UI consistent with the system's light or dark
// preference while giving controls and surfaces a quieter, accessible palette.
type sovrelTheme struct{}

func (sovrelTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	if variant == theme.VariantDark {
		switch name {
		case theme.ColorNameBackground:
			return color.NRGBA{R: 18, G: 25, B: 38, A: 255}
		case theme.ColorNameButton, theme.ColorNameInputBackground, theme.ColorNameMenuBackground:
			return color.NRGBA{R: 31, G: 42, B: 59, A: 255}
		case theme.ColorNameForeground:
			return color.NRGBA{R: 238, G: 243, B: 250, A: 255}
		case theme.ColorNamePrimary, theme.ColorNameHyperlink:
			return color.NRGBA{R: 123, G: 171, B: 255, A: 255}
		case theme.ColorNameForegroundOnPrimary:
			return color.NRGBA{R: 18, G: 25, B: 38, A: 255}
		case theme.ColorNameInputBorder, theme.ColorNameSeparator:
			return color.NRGBA{R: 55, G: 70, B: 91, A: 255}
		case theme.ColorNamePlaceHolder, theme.ColorNameDisabled:
			return color.NRGBA{R: 166, G: 183, B: 205, A: 255}
		case theme.ColorNameSelection, theme.ColorNameHover:
			return color.NRGBA{R: 48, G: 66, B: 94, A: 255}
		}
	} else {
		switch name {
		case theme.ColorNameBackground:
			return color.NRGBA{R: 246, G: 248, B: 252, A: 255}
		case theme.ColorNameButton, theme.ColorNameInputBackground, theme.ColorNameMenuBackground:
			return color.NRGBA{R: 255, G: 255, B: 255, A: 255}
		case theme.ColorNameForeground:
			return color.NRGBA{R: 28, G: 42, B: 62, A: 255}
		case theme.ColorNamePrimary, theme.ColorNameHyperlink:
			return color.NRGBA{R: 38, G: 96, B: 205, A: 255}
		case theme.ColorNameForegroundOnPrimary:
			return color.NRGBA{R: 255, G: 255, B: 255, A: 255}
		case theme.ColorNameInputBorder, theme.ColorNameSeparator:
			return color.NRGBA{R: 215, G: 224, B: 236, A: 255}
		case theme.ColorNamePlaceHolder, theme.ColorNameDisabled:
			return color.NRGBA{R: 105, G: 121, B: 144, A: 255}
		case theme.ColorNameSelection, theme.ColorNameHover:
			return color.NRGBA{R: 222, G: 232, B: 249, A: 255}
		}
	}
	return theme.DefaultTheme().Color(name, variant)
}

func (sovrelTheme) Font(style fyne.TextStyle) fyne.Resource {
	return theme.DefaultTheme().Font(style)
}

func (sovrelTheme) Icon(name fyne.ThemeIconName) fyne.Resource {
	return theme.DefaultTheme().Icon(name)
}

func (sovrelTheme) Size(name fyne.ThemeSizeName) float32 {
	return theme.DefaultTheme().Size(name)
}
