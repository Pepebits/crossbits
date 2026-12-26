package source

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Pepebits/crossbits/internal/safehttp"
	"github.com/Pepebits/crossbits/internal/text"
)

const (
	feedMaxBody  = 3 << 20
	feedMaxItems = 50

	atomNS = "http://www.w3.org/2005/Atom"
	rss1NS = "http://purl.org/rss/1.0/"
)

// Feed reads RSS or Atom. It needs no credential.
type Feed struct {
	http *safehttp.Client
	url  string
	home string // the site the feed says it belongs to
}

func NewFeed(client *safehttp.Client, address string) *Feed { return &Feed{http: client, url: address} }

// FeedURL checks the address of a feed, which can carry a query.
func FeedURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return "", text.Errorf("the address must look like https://example.com")
	}
	u.Host, u.Fragment = strings.ToLower(u.Host), ""
	return u.String(), nil
}

type feedText struct {
	XMLName xml.Name
	Type    string `xml:"type,attr"`
	Text    string `xml:",chardata"`
}

type feedLink struct {
	XMLName xml.Name
	Href    string `xml:"href,attr"`
	Rel     string `xml:"rel,attr"`
	Text    string `xml:",chardata"`
}

type feedMedia struct {
	URL    string `xml:"url,attr"`
	Type   string `xml:"type,attr"`
	Medium string `xml:"medium,attr"`
}

type feedItem struct {
	Titles      []feedText `xml:"title"`
	GUID        string     `xml:"guid"`
	ID          string     `xml:"id"`
	Links       []feedLink `xml:"link"`
	PubDate     string     `xml:"pubDate"`
	Published   string     `xml:"published"`
	Updated     string     `xml:"updated"`
	Date        string     `xml:"http://purl.org/dc/elements/1.1/ date"`
	Description []feedText `xml:"description"`
	Summary     []feedText `xml:"summary"`
	Content     []feedText `xml:"http://www.w3.org/2005/Atom content"`
	Creator     string     `xml:"http://purl.org/dc/elements/1.1/ creator"`
	Authors     []struct {
		XMLName xml.Name
		Name    string `xml:"name"`
	} `xml:"author"`
	Categories []struct {
		XMLName xml.Name
		Term    string `xml:"term,attr"`
		Label   string `xml:"label,attr"`
		Text    string `xml:",chardata"`
	} `xml:"category"`
	Enclosures []feedMedia `xml:"enclosure"`
	Media      []feedMedia `xml:"http://search.yahoo.com/mrss/ content"`
	Thumbs     []feedMedia `xml:"http://search.yahoo.com/mrss/ thumbnail"`
	Group      struct {
		Thumbs []feedMedia `xml:"http://search.yahoo.com/mrss/ thumbnail"`
	} `xml:"http://search.yahoo.com/mrss/ group"`
}

type feedDocument struct {
	XMLName xml.Name
	Channel struct {
		Links []feedLink `xml:"link"`
		Items []feedItem `xml:"item"`
	} `xml:"channel"`
	Links   []feedLink `xml:"link"`
	Items   []feedItem `xml:"item"`
	Entries []feedItem `xml:"entry"`
}

// own tells the elements of the feed itself from those of its extensions, which repeat names.
func own(n xml.Name) bool { return n.Space == "" || n.Space == atomNS || n.Space == rss1NS }

func firstText(list []feedText) string {
	for _, t := range list {
		if own(t.XMLName) {
			if t.XMLName.Space == atomNS && (t.Type == "" || t.Type == "text") {
				return spaces(t.Text)
			}
			return Plain(t.Text)
		}
	}
	return ""
}

func (f *Feed) link(list []feedLink) string {
	for _, l := range list {
		if !own(l.XMLName) || l.Rel != "" && l.Rel != "alternate" {
			continue
		}
		raw := strings.TrimSpace(l.Href)
		if raw == "" {
			raw = strings.TrimSpace(l.Text)
		}
		base, err1 := url.Parse(f.url)
		u, err2 := url.Parse(raw)
		if raw == "" || err1 != nil || err2 != nil {
			continue
		}
		if u = base.ResolveReference(u); u.Scheme == "https" || u.Scheme == "http" {
			return u.String()
		}
	}
	return ""
}

func (f *Feed) item(x feedItem) Item {
	i := Item{Title: firstText(x.Titles), URL: f.link(x.Links), Excerpt: firstText(slices.Concat(x.Summary, x.Description, x.Content))}
	i.Excerpt = clip(i.Excerpt, 500)
	if i.Title == "" { // a note without a title
		i.Title = clip(i.Excerpt, 100)
	}
	id := strings.TrimSpace(x.GUID + x.ID)
	if guid := strings.TrimSpace(x.GUID); i.URL == "" && strings.HasPrefix(guid, "http") {
		i.URL = guid
	}
	if id == "" {
		id = i.URL
	}
	i.ExternalID = ShortID(id)
	for _, d := range []string{x.PubDate, x.Published, x.Date, x.Updated} {
		if t, ok := feedTime(d); ok {
			i.PublishedAt = t
			break
		}
	}
	for _, c := range x.Categories {
		name := spaces(c.Label)
		for _, other := range []string{c.Term, c.Text} {
			if name == "" {
				name = spaces(other)
			}
		}
		if own(c.XMLName) && name != "" && len(i.Tags) < 20 {
			i.Tags = append(i.Tags, NewTerm(name))
		}
	}
	author := spaces(x.Creator)
	for _, a := range x.Authors {
		if author == "" && own(a.XMLName) {
			author = spaces(a.Name)
		}
	}
	if author != "" {
		i.Authors = []Term{NewTerm(author)}
	}
	for _, m := range slices.Concat(x.Enclosures, x.Media, x.Thumbs, x.Group.Thumbs) {
		if i.Image == "" && (strings.HasPrefix(m.Type, "image/") || m.Medium == "image" || m.Type == "" && m.Medium == "") {
			i.Image = strings.TrimSpace(m.URL)
		}
	}
	return i
}

// read returns what the feed holds now, newest first.
func (f *Feed) read(ctx context.Context) ([]Item, error) {
	res, err := f.http.Do(ctx, safehttp.Request{Method: http.MethodGet, URL: f.url, MaxBody: feedMaxBody,
		Header: map[string]string{"Accept": "application/atom+xml, application/rss+xml, application/xml;q=0.9, text/html;q=0.5, */*;q=0.1"}})
	if err != nil {
		return nil, err
	}
	if res.Status >= 300 && res.Status < 400 {
		if to := f.resolve(res.Header.Get("Location")); to != "" {
			return nil, f.other(to, text.Errorf("the feed has moved: use %s", to))
		}
	}
	if res.Status != http.StatusOK {
		return nil, text.Errorf("the feed answered %s", res.Status)
	}
	var doc feedDocument
	d := xml.NewDecoder(bytes.NewReader(res.Body))
	d.Strict, d.Entity, d.CharsetReader = false, xml.HTMLEntity, charset
	err = d.Decode(&doc)
	if root := strings.ToLower(doc.XMLName.Local); err != nil || root != "rss" && root != "rdf" && root != "feed" {
		if to := f.discover(res.Body); to != "" && to != f.url {
			return nil, f.other(to, text.Errorf("that is a page. Its feed is %s", to))
		}
		return nil, text.Errorf("that is not an RSS or Atom feed")
	}
	f.home = f.link(slices.Concat(doc.Channel.Links, doc.Links))
	var items []Item
	for _, x := range slices.Concat(doc.Channel.Items, doc.Items, doc.Entries) {
		// Without a date nobody can tell whether it is new.
		if i := f.item(x); i.Title != "" && i.URL != "" && !i.PublishedAt.IsZero() {
			items = append(items, i)
		}
	}
	if len(items) == 0 && len(doc.Channel.Items)+len(doc.Items)+len(doc.Entries) > 0 {
		return nil, text.Errorf("the entries of the feed have no title, link or date")
	}
	slices.SortStableFunc(items, func(a, b Item) int { return b.PublishedAt.Compare(a.PublishedAt) })
	return items[:min(len(items), feedMaxItems)], nil
}

func (f *Feed) other(to string, err error) error {
	return &OtherAddress{URL: to, Same: site(to) == site(f.url), error: err}
}

func (f *Feed) resolve(link string) string {
	return f.link([]feedLink{{Href: html.UnescapeString(link)}})
}

var (
	pageLink = regexp.MustCompile(`(?i)<link\s[^>]*>`)
	feedType = regexp.MustCompile(`(?i)type\s*=\s*["']?application/(?:rss|atom)\+xml`)
	pageHref = regexp.MustCompile(`(?i)href\s*=\s*["']?([^"'\s>]+)`)
)

// discover finds the feed that a page announces, for who writes the address of the page.
func (f *Feed) discover(page []byte) string {
	for _, tag := range pageLink.FindAll(page, 200) {
		if m := pageHref.FindSubmatch(tag); m != nil && feedType.Match(tag) {
			return f.resolve(string(m[1]))
		}
	}
	return ""
}

// Every is slower than for one's own blog: a feed may be of somebody else.
func (f *Feed) Every() time.Duration { return 10 * time.Minute }

// Owns accepts links to the site of the feed and to the one the feed says it belongs to.
func (f *Feed) Owns(link string) bool {
	u, err := url.Parse(link)
	return err == nil && u.User == nil && u.Host != "" && (site(link) == site(f.url) || site(link) == site(f.home))
}

func site(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(u.Host), "www.")
}

func (f *Feed) List(ctx context.Context, since time.Time) ([]Item, error) {
	items, err := f.read(ctx)
	if err != nil {
		return nil, err
	}
	items = slices.DeleteFunc(items, func(i Item) bool { return !i.PublishedAt.After(since) })
	slices.Reverse(items)
	return items, nil
}

func (f *Feed) Get(ctx context.Context, ref string) (Item, error) {
	items, err := f.read(ctx)
	if err != nil {
		return Item{}, err
	}
	for _, i := range items {
		if i.ExternalID == ref || i.URL == ref {
			return i, nil
		}
	}
	past := &NotListed{}
	if len(items) > 0 {
		past.Oldest = items[len(items)-1].PublishedAt
	}
	return Item{}, past
}

func (f *Feed) Latest(ctx context.Context) (Item, error) {
	items, err := f.read(ctx)
	if err != nil {
		return Item{}, err
	}
	if len(items) == 0 {
		return Item{}, ErrEmpty
	}
	return items[0], nil
}

func (f *Feed) Check(ctx context.Context) (text.Message, error) {
	item, err := f.Latest(ctx)
	if errors.Is(err, ErrEmpty) {
		return text.New("the feed works and is empty"), nil
	}
	if err != nil {
		return text.Message{}, err
	}
	if !f.Owns(item.URL) {
		return text.Message{}, text.Errorf("the links of the feed go to %s, which is not its site", siteOf(item.URL))
	}
	return found(item), nil
}

// ---------- small tools ----------

var (
	hidden = regexp.MustCompile(`(?is)<(script|style)\b.*?</(script|style)\s*>|<!--.*?-->`)
	tag    = regexp.MustCompile(`</?[A-Za-z!][^>]*>`)
	blank  = regexp.MustCompile(`[\s\p{Zs}\p{Cc}]+`)
)

func spaces(s string) string { return strings.TrimSpace(blank.ReplaceAllString(s, " ")) }

// Plain takes the text out of a piece of HTML. The result is only text: whoever shows it still escapes it.
func Plain(s string) string {
	return spaces(html.UnescapeString(tag.ReplaceAllString(hidden.ReplaceAllString(s, " "), " ")))
}

// ShortID keeps an id that is easy to handle: a long one or one with odd characters becomes its hash.
func ShortID(id string) string {
	if len(id) <= 120 && !strings.ContainsFunc(id, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return id
	}
	h := sha256.Sum256([]byte(id))
	return hex.EncodeToString(h[:16])
}

var unaccent = strings.NewReplacer("á", "a", "à", "a", "â", "a", "ä", "a", "ã", "a", "é", "e", "è", "e", "ê", "e", "ë", "e", "í", "i", "ì", "i", "î", "i", "ï", "i",
	"ó", "o", "ò", "o", "ô", "o", "ö", "o", "õ", "o", "ú", "u", "ù", "u", "û", "u", "ü", "u", "ñ", "n", "ç", "c")

var notSlug = regexp.MustCompile(`[^\p{L}\p{N}]+`)

// NewTerm gives a tag or an author the slug that the filters of a recipe use.
func NewTerm(name string) Term {
	return Term{Name: name, Slug: strings.Trim(notSlug.ReplaceAllString(unaccent.Replace(strings.ToLower(name)), "-"), "-")}
}

var zones = map[string]string{"UT": "+0000", "UTC": "+0000", "GMT": "+0000", "Z": "+0000", "EST": "-0500", "EDT": "-0400", "CST": "-0600",
	"CDT": "-0500", "MST": "-0700", "MDT": "-0600", "PST": "-0800", "PDT": "-0700", "CET": "+0100", "CEST": "+0200"}

func feedTime(s string) (time.Time, bool) {
	s = spaces(s)
	if i := strings.LastIndexByte(s, ' '); i > 0 {
		if offset, ok := zones[s[i+1:]]; ok {
			s = s[:i+1] + offset
		}
	}
	for _, layout := range []string{time.RFC3339, "Mon, 2 Jan 2006 15:04:05 -0700", "2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04 -0700", "2 Jan 2006 15:04 -0700",
		"2006-01-02T15:04:05", "2006-01-02T15:04Z07:00", "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), t.Year() > 1970
		}
	}
	return time.Time{}, false
}

// charset reads the two old encodings that are still seen. Any other one is an error.
func charset(name string, in io.Reader) (io.Reader, error) {
	switch strings.ToLower(name) {
	case "utf-8", "utf8", "us-ascii", "ascii":
		return in, nil
	case "iso-8859-1", "iso-8859-15", "latin1", "windows-1252":
		b, err := io.ReadAll(in)
		if err != nil {
			return nil, err
		}
		var out strings.Builder
		for _, c := range b {
			if c >= 0x80 && c < 0xA0 {
				out.WriteRune([]rune("€\u0081‚ƒ„…†‡ˆ‰Š‹Œ\u008dŽ\u008f\u0090‘’“”•–—˜™š›œ\u009džŸ")[c-0x80])
			} else {
				out.WriteRune(rune(c))
			}
		}
		return strings.NewReader(out.String()), nil
	}
	return nil, text.Errorf("the feed uses an encoding that is not supported: %s", name)
}
