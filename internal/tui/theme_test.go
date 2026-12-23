// The palette (theme.go): the colour helpers, the theme selection and the
// repaint on the terminal's answer.

package tui

import (
	"testing"
)

// The warm (boost) and cool (cut) EQ knob colours — which signal a tone band's
// sign (eqSliderRow) — are distinct, asserted at the style level so it's
// independent of the test terminal's colour profile.
func TestToneKnobsDistinct(t *testing.T) {
	for _, dark := range []bool{true, false} {
		th := newThemeFor(dark)
		if th.warmKnob.GetForeground() == th.coolKnob.GetForeground() {
			t.Errorf("dark=%v: the warm (boost) and cool (cut) knobs should be different colours", dark)
		}
	}
}

// theme = light|dark decides the palette; auto follows the terminal's answer
// and stays dark until it comes.
func TestThemeSelection(t *testing.T) {
	m, _, _ := makeModel(t)
	m.sty = nil
	m.ensureTheme()
	if !m.themeDark {
		t.Error("auto with no answer should be dark")
	}
	light := false
	m.bgDark = &light
	m.ensureTheme()
	if m.themeDark {
		t.Error("a light background should switch the palette")
	}
	m.cfg.Theme = "dark"
	m.ensureTheme()
	if !m.themeDark {
		t.Error("theme = dark should win over the terminal")
	}
	m.cfg.Theme = "light"
	m.bgDark = nil
	m.ensureTheme()
	if m.themeDark {
		t.Error("theme = light should win with no answer")
	}
	// the two palettes differ where it matters
	if newThemeFor(true).sTxt.GetForeground() == newThemeFor(false).sTxt.GetForeground() {
		t.Error("light and dark text colours should differ")
	}
	// the light palette renders every view inside the frame too
	m.rows, m.cols = 40, 120
	for _, v := range []view{viewPlayer, viewEQ, viewDiag, viewSearch, viewHelp} {
		m.view = v
		render(t, m)
	}
}
