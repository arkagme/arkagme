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
	"strings"
	"time"
)

// All copy lives here.
const (
	name     = "Arkaprava Gaine"
	affil1   = "MS by Research, IIIT Hyderabad"
	affil2   = "Precog · DemocratiseResearch"
	abstract = `I work on the systems side of applied ML: low-latency
model inference, event-driven pipelines on Redis Streams,
and document understanding over messy scientific PDFs,
running in production for public research platforms.`
	caption1  = " One dot per day, %s (centre) to today (rim)."
	caption2  = "Dot size is that day’s contributions."
	statLast  = "in the last 365 days"
	statPRs   = "pull requests merged"
	statRepos = "repositories contributed to"
	statSince = "contributions since %d"
	compiled  = "Compiled %s by a GitHub Action"
	dateFmt   = "2 Jan 2006"
)

//go:embed fonts/literata-400.woff2
var font400 []byte

//go:embed fonts/literata-600.woff2
var font600 []byte

type palette struct{ ink, mute, line, accent string }

var palettes = []struct {
	file string
	p    palette
}{
	{"spiral-light.svg", palette{"#1f2328", "#59636e", "#d1d9e0", "#c1121f"}},
	{"spiral-dark.svg", palette{"#e6edf3", "#9198a1", "#30363d", "#ff6b6b"}},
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
		w   int
		src []byte
	}{{400, font400}, {600, font600}} {
		fmt.Fprintf(&b, `@font-face{font-family:Lit;font-weight:%d;src:url(data:font/woff2;base64,%s) format("woff2")}`, f.w, base64.StdEncoding.EncodeToString(f.src))
	}
	return b.String()
}

var esc = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")

func commas(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func render(d data, p palette, css string) []byte {
	var b strings.Builder
	f := func(format string, a ...any) { fmt.Fprintf(&b, format, a...) }
	text := func(x, y float64, size int, fill, attrs, body string) {
		f(`<text x="%g" y="%g" font-family="Lit, Georgia, serif" font-size="%d" fill="%s"%s>%s</text>`, x, y, size, fill, attrs, body)
	}
	f(`<svg xmlns="http://www.w3.org/2000/svg" width="880" viewBox="0 0 880 430"><style>%s</style>`, css)

	const cx, cy, T = 205.0, 205.0, 6 * 2 * math.Pi
	max := 1
	for _, v := range d.days {
		if v > max {
			max = v
		}
	}
	var zero, hot strings.Builder
	var tx, ty float64
	for i, v := range d.days {
		th := T * math.Sqrt(float64(i+24)/float64(N-1+24))
		r := 12 + 152*th/T
		x, y := cx+r*math.Cos(th-math.Pi/2), cy+r*math.Sin(th-math.Pi/2)
		tx, ty = x, y
		if v == 0 {
			fmt.Fprintf(&zero, `<circle cx="%.1f" cy="%.1f" r="1.2"/>`, x, y)
		} else {
			k := float64(v) / float64(max)
			fmt.Fprintf(&hot, `<circle cx="%.1f" cy="%.1f" r="%.2f" fill-opacity="%.2f"/>`, x, y, 1.6+k*4.2, 0.45+0.55*k)
		}
	}
	f(`<g fill="%s">%s</g><g fill="%s">%s</g>`, p.line, zero.String(), p.accent, hot.String())
	f(`<circle cx="%.1f" cy="%.1f" r="8" fill="none" stroke="%s" stroke-width="1.5"/>`, tx, ty, p.ink)
	text(math.Round((tx+14)*10)/10, math.Round((ty+4)*10)/10, 12, p.ink, "", "today")
	text(cx, cy-2, 12, p.mute, ` text-anchor="middle"`, "365")
	text(cx, cy+12, 12, p.mute, ` text-anchor="middle"`, "days")
	text(40, 398, 12, p.ink, "", `<tspan font-weight="600">Fig. 1.</tspan>`+esc.Replace(fmt.Sprintf(caption1, d.start.Format(dateFmt))))
	text(40, 416, 12, p.mute, "", esc.Replace(caption2))

	text(420, 78, 38, p.ink, ` font-weight="600" letter-spacing="-0.8"`, esc.Replace(name))
	text(420, 106, 14, p.mute, "", esc.Replace(affil1))
	text(420, 126, 14, p.mute, "", esc.Replace(affil2))
	for i, line := range strings.Split(abstract, "\n") {
		text(420, float64(170+21*i), 14, p.ink, "", esc.Replace(line))
	}
	f(`<line x1="420" y1="262" x2="840" y2="262" stroke="%s"/>`, p.line)
	stats := []struct {
		n     int
		label string
	}{
		{d.total, fmt.Sprintf(statSince, d.firstYear)},
		{sum(d.days), statLast},
		{d.prs, statPRs},
		{d.repos, statRepos},
	}
	for i, s := range stats {
		x, y := float64(420+(i%2)*220), float64(294+(i/2)*62)
		fill := p.ink
		if i == 0 {
			fill = p.accent
		}
		text(x, y, 30, fill, ` font-weight="600" letter-spacing="-0.6"`, commas(s.n))
		text(x, y+22, 13, p.mute, "", esc.Replace(s.label))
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
