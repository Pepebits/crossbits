package source

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Pepebits/crossbits/internal/safehttp"
)

func feed(t *testing.T, answer http.HandlerFunc) *Feed {
	srv := httptest.NewServer(answer)
	t.Cleanup(srv.Close)
	return NewFeed(safehttp.New(safehttp.Options{AllowLocal: true}), srv.URL+"/feed")
}

func fixed(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, strings.ReplaceAll(body, "SITE", "http://"+r.Host))
	}
}

const rss2 = `<?xml version="1.0"?><rss version="2.0" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:media="http://search.yahoo.com/mrss/"
 xmlns:atom="http://www.w3.org/2005/Atom" xmlns:itunes="http://www.itunes.com/dtds/podcast-1.0.dtd"><channel><title>Blog</title>
 <atom:link href="SITE/feed" rel="self"/><link>https://www.blog.test</link>
 <item><title>Old</title><link>https://blog.test/old</link><guid>1</guid><pubDate>Wed, 23 Dec 2026 10:00:00 GMT</pubDate></item>
 <item><media:title>wrong</media:title><title><![CDATA[Tom &amp; <b>Jerry</b>]]></title><itunes:title>wrong</itunes:title><link>https://blog.test/new?a=1&amp;b=2</link>
 <guid isPermaLink="false">a long id with spaces</guid><pubDate>Thu, 24 Dec 2026 05:00:00 EST</pubDate><dc:creator>Ana Núñez</dc:creator>
 <category>Inteligencia Artificial</category><itunes:category text="wrong"/><description>&lt;p&gt;Hola&lt;/p&gt;&lt;script&gt;alert(1)&lt;/script&gt; mundo&amp;nbsp;!</description>
 <enclosure url="https://blog.test/a.mp3" type="audio/mpeg"/><media:content url="https://blog.test/a.png" medium="image"/></item>
 <item><title>No date</title><link>https://blog.test/x</link></item></channel></rss>`

const atom1 = `<feed xmlns="http://www.w3.org/2005/Atom" xmlns:media="http://search.yahoo.com/mrss/"><link rel="self" href="SITE/feed"/><link rel="alternate" href="SITE/"/>
 <entry><id>tag:x,2026:1</id><title>v1.2 &lt;beta></title><link rel="edit" href="SITE/edit"/><link href="/releases/1"/><updated>2026-12-25T10:00:00+01:00</updated>
 <published>2026-12-24T10:00:00+01:00</published><author><name>Ana</name></author><category term="go"/><content type="html">&lt;b>Notes&lt;/b></content>
 <media:group><media:thumbnail url="https://i.test/1.jpg"/></media:group></entry></feed>`

const rdf = `<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns="http://purl.org/rss/1.0/" xmlns:dc="http://purl.org/dc/elements/1.1/">
 <channel><link>SITE</link></channel><item><title>Uno</title><link>SITE/1</link><dc:date>2026-12-24T10:00:00Z</dc:date></item></rdf:RDF>`

func TestFeedFormats(t *testing.T) {
	f := feed(t, fixed(rss2))
	item, err := f.Latest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if item.Title != "Tom & Jerry" || item.URL != "https://blog.test/new?a=1&b=2" || item.Excerpt != "Hola mundo !" || item.Image != "https://blog.test/a.png" ||
		!item.PublishedAt.Equal(time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)) || len(item.ExternalID) != 32 ||
		fmt.Sprint(item.Tags, item.Authors) != "[{inteligencia-artificial Inteligencia Artificial}] [{ana-nunez Ana Núñez}]" {
		t.Errorf("%+v", item)
	}
	if !f.Owns(item.URL) || f.Owns("https://evil.test/") || f.Owns("https://a@blog.test/") || f.Owns("") {
		t.Error("whose links are they?")
	}
	list, err := f.List(context.Background(), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || len(list) != 2 || list[0].Title != "Old" {
		t.Errorf("oldest first: %+v %v", list, err)
	}
	if got, err := f.Get(context.Background(), item.ExternalID); err != nil || got.Title != item.Title {
		t.Errorf("get: %+v %v", got, err)
	}
	var past *NotListed
	if _, err := f.Get(context.Background(), "other"); !errors.As(err, &past) || past.Oldest.Day() != 23 {
		t.Errorf("not listed: %v", err)
	}

	f = feed(t, fixed(atom1))
	item, err = f.Latest(context.Background())
	if err != nil || item.Title != "v1.2 <beta>" || !strings.HasSuffix(item.URL, "/releases/1") || item.Excerpt != "Notes" || item.PublishedAt.Day() != 24 ||
		item.Image != "https://i.test/1.jpg" || item.Authors[0].Name != "Ana" || item.Tags[0].Slug != "go" || item.ExternalID != "tag:x,2026:1" || !f.Owns(item.URL) {
		t.Errorf("%+v %v", item, err)
	}
	if item, err = feed(t, fixed(rdf)).Latest(context.Background()); err != nil || item.Title != "Uno" {
		t.Errorf("%+v %v", item, err)
	}
	latin := "<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?><rss><channel><item><title>A\xf1o \x80</title><link>https://a.test/</link><pubDate>2026-12-24</pubDate></item></channel></rss>"
	if item, err = feed(t, fixed(latin)).Latest(context.Background()); err != nil || item.Title != "Año €" {
		t.Errorf("%+v %v", item, err)
	}
}

func TestFeedProblems(t *testing.T) {
	entry := `<item><title>A</title><link>https://other.test/a</link><pubDate>2026-12-24</pubDate></item>`
	for _, c := range []struct {
		answer http.HandlerFunc
		want   string
	}{
		{fixed(`<html><head><link rel="alternate" type="application/rss+xml" title="x" href="/rss/?a=1&amp;b=2"></head><br></html>`), "/rss/?a=1&b=2"},
		{fixed("<html><p>nothing"), "not an RSS"}, {fixed(""), "not an RSS"}, {fixed(`{"a":1}`), "not an RSS"},
		{fixed("<rss><channel><item><title>A</title></item></channel></rss>"), "no title, link or date"},
		{fixed("<rss><channel>" + entry + "</channel></rss>"), "not its site"},
		{fixed(strings.Repeat("<a>", 2<<20)), "too large"},
		{func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/new", 301) }, "/new"},
		{func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }, "500"},
		// Entities of its own are not expanded, so a small file cannot fill the memory.
		{fixed(`<!DOCTYPE x [<!ENTITY a "aaaaaaaaaa"><!ENTITY b "&a;&a;&a;"><!ENTITY f SYSTEM "file:///etc/passwd">]><rss><channel><item><title>&b;&f;</title></item></channel></rss>`), "no title"},
	} {
		if _, err := feed(t, c.answer).Check(context.Background()); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("want %q: %v", c.want, err)
		}
	}
	if _, err := feed(t, fixed("<rss><channel></channel></rss>")).Check(context.Background()); err != nil {
		t.Errorf("an empty feed: %v", err)
	}
	for _, bad := range []string{"", "blog.test", "ftp://a.test", "https://a:b@c.test/"} {
		if got, err := FeedURL(bad); err == nil {
			t.Errorf("%q: %s", bad, got)
		}
	}
}
