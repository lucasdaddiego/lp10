// The help view (?): every key, grouped by the view it belongs to. A reference
// page, not a tutorial — the footers carry the two or three keys each view
// needs most, this carries all of them.

package tui

// helpGroups is the help page: a title and its key lines, in reading order.
var helpGroups = []struct {
	title string
	keys  [][2]string // key, meaning
}{
	{"views", [][2]string{
		{"1 · 2 · 3 · 4", "playing · search · sound · system"},
		{"tab · shift+tab", "next · previous view"},
		{"esc", "back to the player (q does the same, then quits from the player)"},
		{"?", "this page · e i open sound and system, and close them again"},
	}},
	{"playing", [][2]string{
		{"space", "play / pause"},
		{"enter", "play / pause too, on the player"},
		{"n · p", "next · previous track"},
		{"↑↓ · + −", "volume"},
		{"m", "mute (in the device: the level stays where it is)"},
		{"←→", "back · forward 10 seconds (Spotify)"},
		{"l", "log in to Spotify: the cover, the position and what is up next"},
		{"s · S", "sleep timer: 15 → 30 → 45 → 60 → 90 min, then off · S cancels"},
	}},
	{"sound", [][2]string{
		{"↑↓", "select a control"},
		{"←→", "adjust it — the device echoes the value it applied"},
		{"enter", "toggle a switch · step the preset"},
	}},
	{"system", [][2]string{
		{"↑↓ · ←→", "scroll · page, when the read-out is taller than the terminal"},
		{"u", "ask the vendor's manifest about updates (the box asks by itself every 4 h)"},
	}},
	{"search", [][2]string{
		{"/", "search Spotify and play on this LP10 (the first time: set up and log in)"},
		{"enter", "search · then play the selected song"},
		{"ctrl+n", "put the selected song next in the queue"},
		{"↑↓", "select a song"},
		{"ctrl+u · ctrl+l", "clear the text · log out of Spotify"},
		{"c", "on the login page: change the client ID · copy the link once the login has started"},
	}},
	{"everywhere", [][2]string{
		{"playback keys", "work from every view that does not use the letter (search: all are text)"},
		{"q", "quit, from the player"},
	}},
}

// helpKeyW is the column the keys print in; the meanings start after it,
// two columns clear of the widest key ("tab · shift+tab").
const helpKeyW = 17

// renderHelp draws the help page into the body. The page is taller than a
// standard 80×24 terminal, so it scrolls the way the diagnostics do — ↑↓ by a
// row, ←→ by a page, through the same diagWindow — and the footer says how
// much is off-screen.
func (m *model) renderHelp(W int) []string {
	t := m.sty.pens()
	var content []string
	for i, g := range helpGroups {
		if i > 0 {
			content = append(content, "")
		}
		content = append(content, m.sectionHead(g.title, W))
		// A meaning wider than its column wraps under itself: the page
		// scrolls, so a second row costs nothing, and a row cut short lost
		// the half of the sentence that said when the key applies.
		for _, k := range g.keys {
			for j, row := range wrapped(t.dmr, k[1], max(W-helpKeyW, 8)) {
				key := spaces(helpKeyW)
				if j == 0 {
					key = t.bri.render(padDisp(k[0], helpKeyW))
				}
				content = append(content, clipStyled(key+row, W))
			}
		}
	}
	foot := "esc · q · ? back to the player"
	tail := []string{"", spaces(W-DispW(foot)) + t.dmr.render(foot)}
	content, hint := m.diagWindow(content, m.bodyRows()-len(tail), "↑↓ scroll")
	switch {
	case hint == "":
	case DispW(hint)+2+DispW(foot) <= W:
		tail[len(tail)-1] = between(t.dim.render(hint), DispW(hint), t.dmr.render(foot), DispW(foot), W)
	default: // too narrow for both: how much is off-screen outranks the way out
		tail[len(tail)-1] = t.dim.render(hint)
	}
	return frameBody(content, tail, m.bodyRows(), false)
}
