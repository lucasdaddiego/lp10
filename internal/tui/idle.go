// The idle screen: with nothing playing, or a pause of half an hour, the
// player shows a large clock, so an idle terminal reads from across the room,
// and says how to get music going.

package tui

import (
	"time"

	"github.com/lucasdaddiego/lp10/internal/protocol"
)

// blockDigits is a 5-row block font for the clock: the ten digits and the
// colon, drawn in full blocks so it reads at a distance.
var blockDigits = map[rune][5]string{
	'0': {"█████", "█   █", "█   █", "█   █", "█████"},
	'1': {"   ██", "    █", "    █", "    █", "    █"},
	'2': {"█████", "    █", "█████", "█    ", "█████"},
	'3': {"█████", "    █", "█████", "    █", "█████"},
	'4': {"█   █", "█   █", "█████", "    █", "    █"},
	'5': {"█████", "█    ", "█████", "    █", "█████"},
	'6': {"█████", "█    ", "█████", "█   █", "█████"},
	'7': {"█████", "    █", "    █", "    █", "    █"},
	'8': {"█████", "█   █", "█████", "█   █", "█████"},
	'9': {"█████", "█   █", "█████", "    █", "█████"},
	':': {" ", "█", " ", "█", " "},
}

// bigClock renders "HH:MM" in the block font: five rows, digits two columns
// apart, the colon one column wide.
func bigClock(now time.Time) []string {
	rows := make([]string, 5)
	for i, r := range now.Format("15:04") {
		glyph, ok := blockDigits[r]
		if !ok {
			continue
		}
		for l := range rows {
			if i > 0 {
				rows[l] += "  "
			}
			rows[l] += glyph[l]
		}
	}
	return rows
}

// wakeHint is the line under "nothing playing": what would wake the box. The
// tunnel cannot say which services are switched on, so it names the three the
// box always runs.
const wakeHint = "press / to find a song · or start one on Spotify, AirPlay or Bluetooth"

// wakeHints are wakeHint and its shorter forms, widest first: a hint cut
// short ends in half a name.
var wakeHints = []string{wakeHint, "press / to find a song · or start one from an app", "press / to find a song"}

// renderIdle is the player's body when nothing plays: the clock when there is
// room for it, then what is paused, or what would wake the box.
func (m *model) renderIdle(s protocol.Snapshot, now time.Time, W, h int) []string {
	ps := m.sty.pens()
	var mid []string
	if h >= 9 {
		for _, row := range bigClock(now) {
			mid = append(mid, ccell(ps.bri.render(row), W))
		}
		mid = append(mid, "")
	}
	what, how := "nothing playing", wakeHints[len(wakeHints)-1]
	for _, hint := range wakeHints {
		if DispW(hint) <= W {
			how = hint
			break
		}
	}
	if label := m.playing(s, now).label(); label != "" {
		what, how = "paused · "+label, "press space to go on"
	} else if s.Paused {
		what, how = "paused", "press space to go on"
	}
	mid = append(mid, ccell(ps.dim.render(Clip(what, W)), W), ccell(ps.dmr.render(Clip(how, W)), W))
	return frameBody(mid, nil, h, true)
}
