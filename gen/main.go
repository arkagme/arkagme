// Command gen draws the profile README "year spiral": the last 365 days of
// GitHub contributions next to a short bio and four numbers, as two SVGs.
package main

import (
	"bytes"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// All copy lives here.
const (
	brand   = "~/arka"
	brand2  = "gme"
	note    = "redrawn every night by a GitHub Action"
	sticker = "hi, I’m Arka"
	name    = "Arkaprava Gaine"
	affil   = "MS by Research, IIIT Hyderabad · Precog · DemocratiseResearch"
	bio     = `I make ML fast and boring to run: low-latency
inference, event-driven pipelines on Redis Streams,
and parsers that make sense of messy scientific PDFs.
All of it in production, for public research platforms.`
	chip      = "fig. 0"
	caption   = "← one mark a day, %s at the centre, today at the rim"
	legend    = "a sticker marks a day with %d+ contributions"
	busiest   = "busiest day"
	busiestOn = "%s on %s"
	today     = "today"
	compiled  = "Compiled %s by a GitHub Action"
	dateFmt   = "2 Jan 2006"
)

// Each stat label is two short lines; the first may take the first year.
var statLabels = [4][2]string{
	{"contributions", "since %d"},
	{"in the last", "365 days"},
	{"pull requests", "merged"},
	{"repos", "contributed to"},
}

//go:embed fonts/grotesk-700.woff2
var fontGrotesk []byte

//go:embed fonts/mono-400.woff2
var fontMono []byte

//go:embed fonts/serif-400.woff2
var fontSerif []byte

// Rosé Pine at night, Catppuccin Latte by day, as on arkagme.com.
type palette struct{ bg, panel, panel2, ink, ink2, ink3, line, soft, sh, lilac, rose, gold string }

var palettes = []struct {
	file string
	p    palette
}{
	{"spiral-light.svg", palette{"#eff1f5", "#ffffff", "#e6e9ef", "#4c4f69", "#5c5f77", "#6c6f85", "#4c4f69", "#ccd0da", "#4c4f69", "#8839ef", "#d20f39", "#df8e1d"}},
	{"spiral-dark.svg", palette{"#191724", "#1f1d2e", "#26233a", "#e0def4", "#b9b6d3", "#908caa", "#908caa", "#403d52", "#6e6a86", "#c4a7e7", "#eb6f92", "#f6c177"}},
}

const N = 365

type data struct {
	days                         []int // N entries, oldest first
	start                        time.Time
	total, firstYear, prs, repos int
}

func main() {
	sample := flag.Bool("sample", false, "use fake data from a fixed seed; no network")
	out := flag.String("out", ".", "directory for the SVGs")
	readme := flag.String("readme", "README.md", "README to stamp with the compile date")
	def := os.Getenv("GITHUB_REPOSITORY_OWNER")
	if def == "" {
		def = "arkagme"
	}
	login := flag.String("login", def, "GitHub login")
	flag.Parse()
	if err := run(*sample, *out, *readme, *login); err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
}

// run builds every output in memory first and only then writes, so an error
// leaves yesterday's files untouched.
func run(sample bool, out, readme, login string) error {
	now := time.Now().UTC()
	var d data
	var err error
	if sample {
		d = sampleData(now)
	} else {
		token := os.Getenv("README_TOKEN")
		if token == "" {
			token = os.Getenv("GH_TOKEN")
		}
		if token == "" {
			return errors.New("no token: set README_TOKEN or GH_TOKEN, or pass -sample")
		}
		if d, err = fetch(token, login, now); err != nil {
			return err
		}
	}
	files := map[string][]byte{}
	css := fontCSS()
	for _, pl := range palettes {
		files[filepath.Join(out, pl.file)] = render(d, pl.p, css)
	}
	if !sample {
		src, err := os.ReadFile(readme)
		if err != nil {
			return err
		}
		s := string(src)
		a, b := strings.Index(s, "<!--compiled-->"), strings.Index(s, "<!--/compiled-->")
		if a < 0 || b < a {
			return fmt.Errorf("%s: missing <!--compiled--> markers", readme)
		}
		a += len("<!--compiled-->")
		files[readme] = []byte(s[:a] + fmt.Sprintf(compiled, now.Format(dateFmt)) + s[b:])
	}
	tmps := map[string]string{}
	for path, b := range files {
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, b, 0o644); err != nil {
			for _, t := range tmps {
				os.Remove(t)
			}
			return err
		}
		tmps[path] = tmp
	}
	for path, tmp := range tmps {
		if err := os.Rename(tmp, path); err != nil {
			return err
		}
	}
	return nil
}

func gql(token, query string, vars map[string]any, out any) error {
	body, _ := json.Marshal(map[string]any{"query": query, "variables": vars})
	req, _ := http.NewRequest("POST", "https://api.github.com/graphql", bytes.NewReader(body))
	req.Header.Set("Authorization", "bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("graphql: %s: %.300s", resp.Status, raw)
	}
	var r struct {
		Data   json.RawMessage
		Errors []struct{ Message string }
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return err
	}
	if len(r.Errors) > 0 {
		return fmt.Errorf("graphql: %s", r.Errors[0].Message)
	}
	return json.Unmarshal(r.Data, out)
}

type repoList []struct {
	Repository struct{ NameWithOwner string }
}

func fetch(token, login string, now time.Time) (data, error) {
	start := now.Truncate(24*time.Hour).AddDate(0, 0, -(N - 1))
	var q1 struct {
		User *struct {
			CreatedAt               time.Time
			PullRequests            struct{ TotalCount int }
			ContributionsCollection struct {
				ContributionCalendar struct {
					Weeks []struct {
						ContributionDays []struct {
							Date              string
							ContributionCount int
						}
					}
				}
			}
		}
	}
	err := gql(token, `query($login:String!,$from:DateTime!,$to:DateTime!){user(login:$login){createdAt pullRequests(states:MERGED){totalCount} contributionsCollection(from:$from,to:$to){contributionCalendar{weeks{contributionDays{date contributionCount}}}}}}`,
		map[string]any{"login": login, "from": start.Format(time.RFC3339), "to": now.Format(time.RFC3339)}, &q1)
	if err != nil {
		return data{}, err
	}
	if q1.User == nil {
		return data{}, fmt.Errorf("user %q not found", login)
	}
	u := q1.User
	byDate := map[string]int{}
	for _, w := range u.ContributionsCollection.ContributionCalendar.Weeks {
		for _, c := range w.ContributionDays {
			byDate[c.Date] = c.ContributionCount
		}
	}
	d := data{days: make([]int, N), start: start, prs: u.PullRequests.TotalCount}
	for i := range d.days {
		d.days[i] = byDate[start.AddDate(0, 0, i).Format("2006-01-02")]
	}

	var q strings.Builder
	q.WriteString(`query($login:String!){user(login:$login){`)
	first, last := u.CreatedAt.Year(), now.Year()
	for y := first; y <= last; y++ {
		to := fmt.Sprintf("%d-12-31T23:59:59Z", y)
		if y == last {
			to = now.Format(time.RFC3339)
		}
		fmt.Fprintf(&q, `y%d:contributionsCollection(from:"%d-01-01T00:00:00Z",to:"%s"){contributionCalendar{totalContributions} commitContributionsByRepository(maxRepositories:100){repository{nameWithOwner}} pullRequestContributionsByRepository(maxRepositories:100){repository{nameWithOwner}}}`, y, y, to)
	}
	q.WriteString(`}}`)
	var q2 struct {
		User map[string]struct {
			ContributionCalendar                 struct{ TotalContributions int }
			CommitContributionsByRepository      repoList
			PullRequestContributionsByRepository repoList
		}
	}
	if err := gql(token, q.String(), map[string]any{"login": login}, &q2); err != nil {
		return data{}, err
	}
	if q2.User == nil {
		return data{}, fmt.Errorf("user %q not found", login)
	}
	repos := map[string]bool{}
	for y := first; y <= last; y++ {
		c := q2.User[fmt.Sprintf("y%d", y)]
		if t := c.ContributionCalendar.TotalContributions; t > 0 {
			d.total += t
			if d.firstYear == 0 {
				d.firstYear = y
			}
		}
		for _, r := range append(c.CommitContributionsByRepository, c.PullRequestContributionsByRepository...) {
			repos[r.Repository.NameWithOwner] = true
		}
	}
	if d.firstYear == 0 {
		d.firstYear = first
	}
	d.repos = len(repos)
	return d, nil
}

func sampleData(now time.Time) data {
	rng := rand.New(rand.NewSource(1304))
	d := data{days: make([]int, N), start: now.Truncate(24*time.Hour).AddDate(0, 0, -(N - 1)), firstYear: 2021, prs: 87, repos: 34}
	for i := range d.days {
		p := 0.65
		if wd := d.start.AddDate(0, 0, i).Weekday(); wd == time.Saturday || wd == time.Sunday {
			p = 0.3
		}
		if rng.Float64() < p {
			d.days[i] = 1 + rng.Intn(5)
			if rng.Float64() < 0.12 {
				d.days[i] += 5 + rng.Intn(15)
			}
		}
		d.total += d.days[i]
	}
	d.total += 640
	return d
}

func fontCSS() string {
	var b strings.Builder
	for _, f := range []struct {
		fam string
		src []byte
	}{{"G", fontGrotesk}, {"M", fontMono}, {"S", fontSerif}} {
		fmt.Fprintf(&b, `@font-face{font-family:%s;src:url(data:font/woff2;base64,%s) format("woff2")}`, f.fam, base64.StdEncoding.EncodeToString(f.src))
	}
	b.WriteString(`.g{font-family:G,'Space Grotesk',system-ui,sans-serif;font-weight:700}.m{font-family:M,'JetBrains Mono',ui-monospace,monospace}.s{font-family:S,'Source Serif 4',Georgia,serif}`)
	return b.String()
}

// The pen draws the year from the centre out, the marks appear behind it,
// then today lands and keeps a slow ripple. Static renderers and reduced
// motion get the finished drawing: no rule hides anything outside a keyframe.
const anim = `.r{animation:draw 3.2s cubic-bezier(.45,0,.25,1) .3s backwards}` +
	`@keyframes draw{from{stroke-dasharray:1;stroke-dashoffset:1}to{stroke-dasharray:1;stroke-dashoffset:0}}` +
	`.late{animation:in .5s ease-out 3.4s backwards}@keyframes in{from{opacity:0}}` +
	`.rip{transform-box:fill-box;transform-origin:center;opacity:0;animation:rip 3s ease-out 3.8s infinite}` +
	`@keyframes rip{0%{opacity:.8;transform:scale(1)}60%,100%{opacity:0;transform:scale(2.6)}}` +
	`@media (prefers-reduced-motion:reduce){*{animation:none!important}.pen{display:none}}`

var esc = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")

func commas(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// n formats a coordinate with at most one decimal.
func n(x float64) string { return strconv.FormatFloat(math.Round(x*10)/10, 'f', -1, 64) }

func render(d data, p palette, css string) []byte {
	var b strings.Builder
	f := func(format string, a ...any) { fmt.Fprintf(&b, format, a...) }
	text := func(x, y float64, class string, size float64, fill, attrs, body string) {
		f(`<text x="%s" y="%s" class="%s" font-size="%s" fill="%s"%s>%s</text>`, n(x), n(y), class, n(size), fill, attrs, body)
	}
	f(`<svg xmlns="http://www.w3.org/2000/svg" width="880" viewBox="0 0 880 460"><style>%s`, css)
	b.WriteString(anim + `</style>`)

	// The sheet: block shadow, panel, header bar.
	f(`<rect x="10" y="10" width="866" height="446" rx="6" fill="%s"/>`, p.sh)
	f(`<rect x="4" y="4" width="866" height="446" rx="6" fill="%s"/>`, p.panel)
	f(`<path d="M4 10a6 6 0 0 1 6-6h854a6 6 0 0 1 6 6v30H4z" fill="%s"/><path d="M4 40h866" stroke="%s" stroke-width="2"/>`, p.panel2, p.line)
	f(`<rect x="4" y="4" width="866" height="446" rx="6" fill="none" stroke="%s" stroke-width="2.5"/>`, p.line)
	text(18, 27, "g", 14, p.ink, "", esc.Replace(brand)+`<tspan fill="`+p.rose+`">`+esc.Replace(brand2)+`</tspan>`)
	text(856, 27, "m", 11.5, p.ink3, ` text-anchor="end"`, esc.Replace(note))
	f(`<rect x="20" y="54" width="360" height="372" rx="4" fill="%s" stroke="%s" stroke-width="2"/>`, p.bg, p.line)

	// Spiral: day i at angle T·sqrt(...), so days sit evenly along the curve.
	const cx, cy, r0, R, T = 200.0, 246.0, 10.0, 142.0, 6 * 2 * math.Pi
	type pt struct{ x, y, ux, uy float64 }
	P := make([]pt, N)
	for i := range P {
		th := T * math.Sqrt(float64(i+24)/float64(N-1+24))
		r := r0 + R*th/T
		ux, uy := math.Cos(th-math.Pi/2), math.Sin(th-math.Pi/2)
		P[i] = pt{cx + r*ux, cy + r*uy, ux, uy}
	}
	max, busy := 0, 0
	var nz []int
	for i, v := range d.days {
		if v > max {
			max, busy = v, i
		}
		if v > 0 {
			nz = append(nz, v)
		}
	}
	sort.Ints(nz)
	q2, q3 := math.MaxInt, math.MaxInt // GitHub-style levels: stickers above the median active day
	if len(nz) > 0 {
		q2, q3 = nz[len(nz)/2], nz[len(nz)*3/4]
	}
	h := func(v int) float64 {
		if max == 0 {
			return 0
		}
		return 14 * math.Pow(float64(v)/float64(max), 0.45)
	}
	var groove, area, ticks, st strings.Builder
	for i, q := range P {
		sep := " "
		if i == 0 {
			sep = "M"
		}
		groove.WriteString(sep + n(q.x) + " " + n(q.y))
		o := h(d.days[i])
		x, y := q.x+q.ux*o, q.y+q.uy*o
		switch {
		case i == 0:
			area.WriteString("M" + n(x) + " " + n(y))
		case i == N-1:
			area.WriteString("L" + n(x) + " " + n(y) + "L")
		default:
			o2 := h(d.days[i+1])
			mx, my := (x+P[i+1].x+P[i+1].ux*o2)/2, (y+P[i+1].y+P[i+1].uy*o2)/2
			area.WriteString("Q" + n(x) + " " + n(y) + " " + n(mx) + " " + n(my))
		}
		if i > 0 && d.start.AddDate(0, 0, i).Day() == 1 {
			fmt.Fprintf(&ticks, "M%s %sl%s %s", n(q.x-q.ux*5), n(q.y-q.uy*5), n(-q.ux*5), n(-q.uy*5))
		}
		if v := d.days[i]; v > q2 {
			r := 3.2
			if v > q3 {
				r = 4.6
			}
			fmt.Fprintf(&st, `<circle cx="%s" cy="%s" r="%s"/>`, n(x), n(y), n(r))
		}
	}
	for i := N - 1; i >= 0; i-- {
		area.WriteString(n(P[i].x) + " " + n(P[i].y) + " ")
	}
	f(`<defs><path id="p" d="%s" pathLength="1"/><g id="st">%s</g>`, groove.String(), st.String())
	f(`<mask id="k"><use href="#p" class="r" fill="none" stroke="#fff" stroke-width="40"/></mask></defs>`)
	f(`<g mask="url(#k)"><path d="%s" stroke="%s" stroke-width="1.5" stroke-linecap="round"/>`, ticks.String(), p.ink3)
	f(`<path d="%sZ" fill="%s" fill-opacity=".22" stroke="%s" stroke-opacity=".7" stroke-width="1.2" stroke-linejoin="round"/>`, strings.TrimSpace(area.String()), p.lilac, p.lilac)
	f(`<use href="#st" x="1.6" y="1.6" fill="%s"/><use href="#st" fill="%s" stroke="%s" stroke-width="1.2"/></g>`, p.sh, p.lilac, p.line)

	// The pen (SMIL, so it needs no copy of the path), then what lands after it.
	f(`<circle class="pen" r="3.5" fill="%s" opacity="0"><animateMotion dur="3.2s" begin=".3s" calcMode="spline" keyPoints="0;1" keyTimes="0;1" keySplines=".45 0 .25 1"><mpath href="#p"/></animateMotion>`, p.rose)
	f(`<animate attributeName="opacity" values="1;1;0" keyTimes="0;.97;1" dur="3.2s" begin=".3s"/></circle>`)
	t := P[N-1]
	f(`<g class="late"><circle cx="%s" cy="%s" r="3.4" fill="%s"/><circle cx="%[1]s" cy="%[2]s" r="8" fill="none" stroke="%[3]s" stroke-width="2"/>`, n(t.x), n(t.y), p.rose)
	text(t.x+14, t.y+4, "m", 11.5, p.ink, "", today)
	if max > 0 {
		// A dashed ring on the busiest mark and a leader to a label in a bottom
		// corner. The leader leaves the spiral radially, then runs along the
		// empty canvas margin, clear of the chip and of today.
		q := P[busy]
		o := h(max)
		bx, by := q.x+q.ux*o, q.y+q.uy*o
		on := fmt.Sprintf(busiestOn, commas(max), d.start.AddDate(0, 0, busy).Format("2 Jan"))
		w := 6.6 * float64(utf8.RuneCountInString(on)) // JetBrains Mono at 11px
		if w < 6.6*float64(len(busiest)) {
			w = 6.6 * float64(len(busiest))
		}
		ex, ey := cx+(bx-cx)*170/math.Hypot(bx-cx, by-cy), cy+(by-cy)*170/math.Hypot(bx-cx, by-cy)
		right := bx >= cx || ey < 100 // the top band routes over the spiral to the right margin
		lx, anchor, edge, margin := 30.0, "", 30+w+6, 28.0
		if right {
			lx, anchor, edge, margin = 370, ` text-anchor="end"`, 370-w-6, 372
		}
		pts := [][2]float64{{bx + q.ux*9, by + q.uy*9}, {ex, ey}}
		switch {
		case ey < 100:
			ux := ex
			if ux > t.x-14 && ux < t.x+58 { // step past the today label
				ux = t.x + 62
			}
			pts = append(pts, [2]float64{ux, 59}, [2]float64{margin, 59}, [2]float64{margin, 390})
		case ey >= 390:
			pts = append(pts, [2]float64{edge, ey}) // already level with the label: stop beside it
		default:
			pts = append(pts, [2]float64{margin, ey}, [2]float64{margin, 390})
		}
		var line strings.Builder
		for _, pt := range pts {
			line.WriteString(n(pt[0]) + "," + n(pt[1]) + " ")
		}
		ax, ay := pts[0][0], pts[0][1] // arrowhead on the ring, pointing at the mark
		hx, hy := ax+(-q.ux*0.87-q.uy*0.5)*5, ay+(-q.uy*0.87+q.ux*0.5)*5
		kx, ky := ax+(-q.ux*0.87+q.uy*0.5)*5, ay+(-q.uy*0.87-q.ux*0.5)*5
		f(`<g fill="none" stroke="%s" stroke-width="1.2">`, p.ink)
		if busy != N-1 { // today already wears a ring
			f(`<circle cx="%s" cy="%s" r="9" stroke-dasharray="2.5 2.5"/>`, n(bx), n(by))
		}
		f(`<polyline points="%s" stroke-dasharray="3 3"/><path d="M%s %sL%s %sL%s %s" stroke-linecap="round" stroke-linejoin="round"/></g>`,
			strings.TrimSpace(line.String()), n(hx), n(hy), n(ax), n(ay), n(kx), n(ky))
		text(lx, 404, "m", 11, p.ink2, anchor, busiest)
		text(lx, 419, "m", 11, p.ink2, anchor, esc.Replace(on))
	}
	f(`</g><circle class="rip" cx="%s" cy="%s" r="8" fill="none" stroke="%s" stroke-width="1.5"/>`, n(t.x), n(t.y), p.rose)
	f(`<rect x="30" y="64" width="58" height="24" rx="4" fill="%s" stroke="%s" stroke-width="2"/>`, p.panel, p.line)
	text(39, 80, "m", 11, p.ink2, "", esc.Replace(chip))

	// Right column.
	f(`<g transform="rotate(-2 408 62)"><rect x="411" y="65" width="112" height="26" rx="5" fill="%s"/>`, p.sh)
	f(`<rect x="408" y="62" width="112" height="26" rx="5" fill="%s" stroke="%s" stroke-width="2"/>`, p.gold, p.line)
	text(420, 79.5, "g", 13.5, "#191724", "", esc.Replace(sticker))
	f(`</g>`)
	text(406, 140, "g", 44, p.ink, ` letter-spacing="-0.4"`, esc.Replace(name))
	text(408, 166, "m", 12, p.ink3, "", esc.Replace(affil))
	for i, line := range strings.Split(bio, "\n") {
		text(408, float64(204+23*i), "s", 15, p.ink2, "", esc.Replace(line))
	}
	f(`<path d="M408 300H852" stroke="%s" stroke-width="2"/>`, p.soft)
	for i, v := range []int{d.total, sum(d.days), d.prs, d.repos} {
		x, fill := float64(408+112*i), p.ink
		if i == 0 {
			fill = p.lilac
		}
		text(x, 336, "g", 26, fill, "", commas(v))
		for j, l := range statLabels[i] {
			if strings.Contains(l, "%d") {
				l = fmt.Sprintf(l, d.firstYear)
			}
			text(x, float64(356+15*j), "m", 11, p.ink3, "", esc.Replace(l))
		}
	}
	text(408, 404, "m", 11.5, p.ink3, "", esc.Replace(fmt.Sprintf(caption, d.start.Format(dateFmt))))
	if len(nz) > 0 {
		f(`<circle cx="414.6" cy="419.6" r="4" fill="%s"/><circle cx="413" cy="418" r="4" fill="%s" stroke="%s" stroke-width="1.2"/>`, p.sh, p.lilac, p.line)
		text(424, 422, "m", 11.5, p.ink3, "", esc.Replace(fmt.Sprintf(legend, q2+1)))
	}
	f(`</svg>`)
	return []byte(b.String())
}

func sum(xs []int) (n int) {
	for _, x := range xs {
		n += x
	}
	return n
}
