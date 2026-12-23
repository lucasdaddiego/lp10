// The equalizer pane: display order, the control verbs that ride the :2018
// tunnel, and the view that draws them as slider rows; the diagnostics
// readout is diag.go's tunnelReadout.

package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lucasdaddiego/lp10/internal/tunnel"
	"github.com/lucasdaddiego/lp10/internal/workers"
)

// eqDisplay is the equalizer's row order by wire code: the EQ enable and the
// preset it applies first (they belong together — the preset colours the sound
// only while EQ is on), then the always-live tone, deep bass, balance, and the
// rarely-touched output cap last.
var eqDisplay = []string{"EQE", "EQS", "TRE", "MID", "BAS", "VBS", "VBI", "BAL", "MXV"}

// eqGroups are the rows a blank one goes before, when the window has room:
// tone, sub bass, output.
var eqGroups = []int{2, 5, 7}

// eqHints are the sound view's footer; the focused control's own note sits in
// the view body.
var eqHints = []string{"↑↓ select · ←→ adjust · enter toggle · esc player · ? help", "↑↓ select · ←→ adjust · enter toggle", "↑↓ select · ←→ adjust"}

// eqOrder maps EQ-strip display position -> index into tunnel.Specs (derived
// from eqDisplay so the wire-level Specs order can change freely).
var eqOrder = func() []int {
	idx := make(map[string]int, len(tunnel.Specs))
	for i, sp := range tunnel.Specs {
		idx[sp.Code] = i
	}
	out := make([]int, len(eqDisplay))
	for d, code := range eqDisplay {
		i, ok := idx[code]
		if !ok {
			panic("eqDisplay names an unknown tunnel code: " + code)
		}
		out[d] = i
	}
	return out
}()

// eqLabel is each control's name in the equalizer view.
var eqLabel = map[string]string{
	"MXV": "Max volume", "EQE": "EQ", "EQS": "Preset", "TRE": "Treble", "MID": "Mid",
	"BAS": "Bass", "VBS": "Sub bass", "VBI": "Sub level", "BAL": "Balance",
}

// eqAbout is the short note the equalizer view shows for the focused control
// — what it does on this box, and the gotcha that goes with it.
var eqAbout = map[string][]string{
	"EQE": {"EQ on applies the selected preset to the sound; off, the preset is silent.",
		"The tone sliders are live either way — they sit on the device's own DSP, not on the preset."},
	"EQS": {"The preset the EQ switch applies, from the device's own list.",
		"←→ picks one, enter steps to the next. It is heard only while EQ is on."},
	"TRE": {"Treble in dB, −10 to +10. Live whatever the EQ switch says."},
	"MID": {"Mid in dB, −10 to +10. Live whatever the EQ switch says."},
	"BAS": {"Bass in dB, −10 to +10. Live whatever the EQ switch says."},
	"VBS": {"The deep-bass enhancer, a switch on the device; its strength is the next row."},
	"VBI": {"How strong the deep-bass effect is, 0 to 100. Heard only while Sub bass is on."},
	"BAL": {"Left / right balance, −100 to +100; plus favours the right channel."},
	"MXV": {"The output ceiling, 30 to 100: the remote, the phone and Spotify all stop here.",
		"A low cap is what makes the volume feel stuck near the top — 100 gives the full range."},
}

// sliderLabelW / sliderValW are the fixed-width columns of the eqSliders rows:
// the band label on the left, the right-aligned value on the right, the track
// filling the width between them.
const (
	sliderLabelW = 12 // "Max volume  " — label column: the longest name (10) + 2 spaces
	sliderValW   = 4  // right-aligned value column: " +10", " 100", "  -1", …
)

// eqSpec returns the tunnel.Spec for the focused EQ-strip position.
func (m *model) eqSpec() tunnel.Spec { return tunnel.Specs[eqOrder[m.eqFocus]] }

// eqAdjust nudges the focused control by dir*step, clamps it, and sends it.
// A control the device hasn't reported yet (slider shows "—") is never nudged:
// that would fabricate a 0 baseline and send it — for MXV a hard cap of the
// speaker's output at 0/5%. Instead the keypress re-queries the control, so a
// lost seed reply self-heals on the next press (the device only broadcasts on
// change, so nothing else would ever repopulate it mid-connection).
func (m *model) eqAdjust(dir int) {
	sp := m.eqSpec()
	cur, known := m.st.EQValue(sp.Code)
	if !known {
		m.queryEQ(sp.Code)
		return
	}
	// cur is the device's raw readback (inbound values are deliberately not
	// clamped), so the addition must not wrap: a hostile MaxInt readback plus
	// a positive step would otherwise clamp to Min — for MXV a hard 0% cap.
	step := dir * sp.Step
	target := cur + step
	switch {
	case step > 0 && target < cur:
		target = sp.Max
	case step < 0 && target > cur:
		target = sp.Min
	}
	// The write range, so the value painted is the value sent: MXV has a
	// floor of 30 on the wire. A ← stops at the floor (32 → 30, not 27); a
	// ← the floor would turn into a raise or a no-op — the cap at the floor,
	// or held below it by another client — sends nothing; → lifts such a cap
	// to the floor.
	write := tunnel.ClampWrite(sp.Code, target)
	if step < 0 && write > tunnel.Clamp(sp.Code, target) && write >= cur {
		return // the floor lifted the step, and the lifted value lowers nothing
	}
	target = write
	if sp.Kind == tunnel.Choice {
		// The preset index stops at the last NAMED preset once the device has
		// listed them (PEQ); before that the spec bound applies.
		if n := len(m.st.EQPresets()); n > 0 {
			target = max(0, min(n-1, target))
		}
	}
	m.sendEQ(sp.Code, target)
}

// eqToggleFocused flips a focused on/off control, or steps a choice control
// to its next option (wrapping). No-op on ranged controls; an unknown value
// re-queries instead, like eqAdjust.
func (m *model) eqToggleFocused() {
	sp := m.eqSpec()
	cur, known := m.st.EQValue(sp.Code)
	switch sp.Kind {
	case tunnel.Toggle:
		if !known {
			m.queryEQ(sp.Code)
			return
		}
		v := 0
		if cur == 0 {
			v = 1
		}
		m.sendEQ(sp.Code, v)
	case tunnel.Choice:
		if !known {
			m.queryEQ(sp.Code)
			return
		}
		hi := sp.Max
		if n := len(m.st.EQPresets()); n > 0 {
			hi = n - 1
		}
		next := cur + 1
		if next > hi || next < 0 {
			next = 0
		}
		m.sendEQ(sp.Code, next)
	}
}

// presetName is the display name for an EQS index: the device's PEQ label, or
// "preset N" when the list hasn't arrived or the index is past it.
func presetName(names []string, idx int) string {
	if idx >= 0 && idx < len(names) && names[idx] != "" {
		return names[idx]
	}
	return "preset " + strconv.Itoa(idx)
}

// balStr formats the balance: "0" centred, "L20" / "R20" for the favoured side
// (the wire sign is positive-right).
func balStr(v int) string {
	switch {
	case v < 0:
		return "L" + strconv.Itoa(-v)
	case v > 0:
		return "R" + strconv.Itoa(v)
	}
	return "0"
}

// queryEQ asks the device to re-broadcast one control's value (no local write,
// no echo hold — the broadcast lands via ApplyTunnel like any other).
func (m *model) queryEQ(code string) {
	nbSend(m.cmds, workers.Command{Code: code, Query: true, TS: time.Now()})
}

// sendEQ records the change optimistically (arming the echo hold) and enqueues
// the tunnel write, never blocking the update loop (drop-oldest like send).
// While the tunnel is down the equalizer is read-only: the write would wait in
// the queue until the worker dropped it (CommandDeadline), leaving a value
// painted that the device never received, so the change is refused and the
// notice says why.
func (m *model) sendEQ(code string, val int) {
	if conn, _ := m.st.EQView(); !conn {
		m.notifyWarn("equalizer read-only · the :2018 tunnel is down", noticeFor)
		return
	}
	m.st.SetEQLocal(code, val)
	nbSend(m.cmds, workers.Command{Code: code, Val: val, TS: time.Now()})
}

// eqSliders renders one horizontal row per EQ band, all W columns wide, in
// display order; renderEQ windows them on a short frame.
func (m *model) eqSliders(W int) []string {
	_, vals := m.st.EQView()
	rows := make([]string, len(eqOrder))
	for d, idx := range eqOrder {
		rows[d] = m.eqSliderRow(idx, vals, m.view == viewEQ && m.eqFocus == d, W)
	}
	return rows
}

// eqWindow cuts the slider rows to the room a short frame leaves them, always
// keeping the focused row: ←→ and enter act on it, so it must never sit past
// the frame's edge (↑ from the first row wraps to Max volume, the last). The
// window moves only as far as the focus needs, like a scrolled list.
func (m *model) eqWindow(rows []string, room int) []string {
	if room >= len(rows) {
		m.eqScroll = 0
		return rows
	}
	room = max(room, 1)
	lo, hi := max(m.eqFocus-room+1, 0), min(m.eqFocus, len(rows)-room)
	m.eqScroll = min(max(m.eqScroll, lo), hi)
	return rows[m.eqScroll : m.eqScroll+room]
}

// moreHint says how many rows of a windowed list are off-screen above and
// below, or "" when all of it shows.
func moreHint(above, below int) string {
	switch {
	case above > 0 && below > 0:
		return fmt.Sprintf("↑ %d · ↓ %d more", above, below)
	case above > 0:
		return fmt.Sprintf("↑ %d more", above)
	case below > 0:
		return fmt.Sprintf("↓ %d more", below)
	}
	return ""
}

// eqSliderRow renders one EQ control as a W-wide horizontal row:
//
//	Toggle: "Label    ● on                        "
//	Ranged: "Label    ────────────●────────────  +3"
//
// The label column is sliderLabelW wide; the value column is sliderValW wide
// (right-aligned); the slider track fills the rest.
func (m *model) eqSliderRow(specIdx int, vals map[string]int, focused bool, W int) string {
	ps := m.sty.pens()
	trackW := max(W-sliderLabelW-sliderValW, 1)
	spec := tunnel.Specs[specIdx]
	v, known := vals[spec.Code]

	// Label column: accent+bold when focused, dim otherwise.
	labelPen := ps.dim
	if focused {
		labelPen = ps.accB
	}
	raw := Clip(eqLabel[spec.Code], sliderLabelW-1)
	labelCell := labelPen.render(raw) + spaces(sliderLabelW-DispW(raw))

	if spec.Kind == tunnel.Toggle {
		if !known {
			// "—" until the device reports the switch, as the other rows say
			// it: "○ off" would claim a state nobody has read.
			return labelCell + ps.dmr.render("—") + spaces(max(trackW+sliderValW-DispW("—"), 0))
		}
		knob, state := "○", "off"
		knobPen, statePen := ps.dmr, ps.dmr
		if v != 0 {
			knob, state = "●", "on"
			knobPen, statePen = ps.acc, ps.acc
		}
		content := knobPen.render(knob) + " " + statePen.render(state)
		// pad content out to fill trackW + sliderValW (the right portion of the row)
		pad := max(trackW+sliderValW-1-1-DispW(state), 0)
		return labelCell + content + spaces(pad)
	}

	if spec.Kind == tunnel.Choice {
		// A selector: every named option in a row, the current one lit. The
		// whole list is clipped to the row, never wrapped; the current name is
		// always drawn first-class when it fits (the device names six). The
		// list starts at the first name when the names up to the current one
		// fit, and late enough to include the current one when they do not —
		// at the narrowest frame the sixth name falls past the row's end.
		names := m.st.EQPresets()
		roomW := trackW + sliderValW
		var parts []string
		used := 0
		cur := -1
		if known {
			cur = v
		}
		n := max(len(names), cur+1)
		start := 0
		if cur > 0 {
			w := DispW(presetName(names, cur))
			for start = cur; start > 0; start-- {
				if w += 3 + DispW(presetName(names, start-1)); w > roomW {
					break
				}
			}
		}
		for i := start; i < n; i++ {
			txt := presetName(names, i)
			segW := DispW(txt)
			if i > start {
				segW += 3
			}
			if used+segW > roomW {
				break
			}
			if i > start {
				parts = append(parts, ps.dmr.render(" · "))
			}
			switch {
			case i == cur && focused:
				parts = append(parts, ps.accB.render(txt))
			case i == cur:
				parts = append(parts, ps.acc.render(txt))
			default:
				parts = append(parts, ps.dmr.render(txt))
			}
			used += segW
		}
		if n == 0 {
			parts = append(parts, ps.dmr.render("—"))
			used = 1
		}
		return labelCell + strings.Join(parts, "") + spaces(max(roomW-used, 0))
	}

	// Ranged: a horizontal slider ────●────
	frac := 0.0
	if known && spec.Max > spec.Min {
		frac = float64(v-spec.Min) / float64(spec.Max-spec.Min)
	}
	knobPos := max(int(frac*float64(trackW-1)+0.5), 0)
	if knobPos >= trackW {
		knobPos = trackW - 1
	}

	// Knob colour: warm for a positive tone boost, cool for a cut, accent otherwise.
	knobPen := ps.dim
	if focused {
		switch {
		case spec.Min < 0 && known && v > 0:
			knobPen = ps.warmKnob
		case spec.Min < 0 && known && v < 0:
			knobPen = ps.coolKnob
		default:
			knobPen = ps.acc
		}
	}
	track := ps.dmr.render(dashes(knobPos)) + knobPen.render("●") + ps.dmr.render(dashes(trackW-1-knobPos))
	if !known {
		// no knob until the device reports the value: one at the left end
		// would read as the minimum, which nobody has read
		track = ps.dmr.render(dashes(trackW))
	}

	// Value column: right-aligned within sliderValW cells.
	valStr := "—"
	if known {
		switch {
		case spec.Code == "BAL":
			valStr = balStr(v)
		case spec.Min < 0:
			valStr = toneStr(v)
		default:
			valStr = strconv.Itoa(v)
		}
	}
	valPen := ps.dim
	if focused {
		valPen = ps.bri
	}
	vraw := Clip(valStr, sliderValW)
	return labelCell + track + spaces(sliderValW-DispW(vraw)) + valPen.render(vraw)
}

// renderEQ is the equalizer view: the nine controls as wide slider rows (as
// many as the frame has room for, the focused one always among them), then a
// note about the focused one. The equalizer rides the :2018 tunnel like the
// player, so a dead tunnel leaves it read-only, at the last known values.
func (m *model) renderEQ(W int) []string {
	t := m.sty.pens()
	tail := []string{"", m.footer(eqHints, W)}
	content := []string{m.sectionHead("Sound", W), ""}
	rows := m.eqSliders(W)
	shown := len(rows)
	if room := m.bodyRows() - len(tail) - len(content); room >= len(rows)+len(eqGroups)+6 {
		m.eqScroll = 0
		for i, row := range rows {
			if slices.Contains(eqGroups, i) {
				content = append(content, "")
			}
			content = append(content, row)
		}
	} else {
		cut := m.eqWindow(rows, room)
		content, shown = append(content, cut...), len(cut)
	}
	// A short frame shows some of the controls: the footer says how many
	// more ↑↓ reach, as the system view and the help page do.
	if hint := moreHint(m.eqScroll, len(rows)-m.eqScroll-shown); hint != "" {
		tail[1] = m.footerFit(eqHints, t.dim.render(hint), DispW(hint), W)
	}
	if conn, _ := m.st.EQView(); !conn {
		content = append(content, "", t.warn.render(Clip(GL["warn"]+" the :2018 control tunnel is down — values are the last known until it returns", W)))
	}
	// The note about the focused control, when the frame has a row for it: a
	// head with its text cut away under it says nothing.
	sp := m.eqSpec()
	if m.bodyRows()-len(tail)-len(content) >= 4 {
		content = append(content, "", m.sectionHead(eqLabel[sp.Code], W), "")
		for _, ln := range eqAbout[sp.Code] {
			content = append(content, wrapped(t.dmr, ln, W)...)
		}
	}
	return frameBody(content, tail, m.bodyRows(), false)
}

// toneStr formats a signed tone value: "+3", "0", "-6" (avoids an odd "+0").
func toneStr(v int) string {
	if v == 0 {
		return "0"
	}
	return fmt.Sprintf("%+d", v)
}
