package source

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Pepebits/crossbits/internal/safehttp"
	"github.com/Pepebits/crossbits/internal/text"
	"github.com/Pepebits/crossbits/internal/vault"
)

const (
	ghostPageSize = 20
	ghostMaxPages = 10
	ghostMaxBody  = 2 << 20
)

var (
	ghostKey  = regexp.MustCompile(`^[0-9a-f]{26}$`)
	ghostID   = regexp.MustCompile(`^[0-9a-f]{24}$`)
	ghostSlug = regexp.MustCompile(`^[\p{L}\p{N}_-]+$`)
)

// Ghost reads a blog through its Content API, which only gives public content.
type Ghost struct {
	http *safehttp.Client
	base string
	key  vault.Secret
}

// ValidGhostKey tells a Content API key from anything else, such as an Admin API key, which could write.
func ValidGhostKey(key vault.Secret) error {
	if !ghostKey.MatchString(key.Reveal()) {
		return text.Errorf("a Ghost Content API key has 26 characters, 0-9 and a-f (the Admin API key is not valid here)")
	}
	return nil
}

// NormalizeURL returns the blog's address without a trailing slash.
func NormalizeURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && u.Scheme != "http") {
		return "", text.Errorf("the address must look like https://example.com")
	}
	return strings.TrimRight(u.Scheme+"://"+strings.ToLower(u.Host)+u.EscapedPath(), "/"), nil
}

func NewGhost(client *safehttp.Client, base string, key vault.Secret) *Ghost {
	return &Ghost{http: client, base: base, key: key}
}

type ghostPost struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	URL         string    `json:"url"`
	Excerpt     string    `json:"excerpt"`
	Image       string    `json:"feature_image"`
	PublishedAt time.Time `json:"published_at"`
	Tags        []Term    `json:"tags"`
	Authors     []Term    `json:"authors"`
}

func (p ghostPost) item() Item {
	return Item{
		ExternalID: p.ID, Title: strings.TrimSpace(p.Title), URL: p.URL, Excerpt: strings.TrimSpace(p.Excerpt), Image: p.Image,
		Tags: p.Tags, Authors: p.Authors, PublishedAt: p.PublishedAt,
	}
}

type ghostReply struct {
	Posts []ghostPost `json:"posts"`
	Meta  struct {
		Pagination struct {
			Next int `json:"next"`
		} `json:"pagination"`
	} `json:"meta"`
	Errors []struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"errors"`
}

func (g *Ghost) get(ctx context.Context, path string, query url.Values) (*ghostReply, error) {
	query.Set("key", g.key.Reveal())
	query.Set("include", "tags,authors")
	query.Set("fields", "id,title,url,excerpt,feature_image,published_at")
	res, err := g.http.Do(ctx, safehttp.Request{
		Method: http.MethodGet, URL: g.base + "/ghost/api/content/posts/" + path + "?" + query.Encode(),
		Header:  map[string]string{"Accept": "application/json", "Accept-Version": "v6.0"},
		MaxBody: ghostMaxBody,
	})
	if err != nil {
		return nil, err
	}
	if res.Status >= 300 && res.Status < 400 {
		return nil, text.Errorf("the blog redirects to another address: use its final address, with or without www")
	}
	var reply ghostReply
	jsonErr := json.Unmarshal(res.Body, &reply)
	kind, message := "", ""
	if len(reply.Errors) > 0 {
		kind, message = reply.Errors[0].Type, ": "+clip(reply.Errors[0].Message, 200)
	}
	switch {
	case res.Status == http.StatusOK && jsonErr == nil:
		return &reply, nil
	case res.Status == http.StatusOK:
		return nil, text.Errorf("Ghost did not answer with valid JSON")
	case res.Status == http.StatusUnauthorized, res.Status == http.StatusForbidden && kind != "":
		return nil, text.Errorf("Ghost%s: %s", message, ErrAuth)
	// Only Ghost's own 404: one from a proxy in front of it says nothing about the post.
	case res.Status == http.StatusNotFound && kind == "NotFoundError":
		return nil, ErrGone
	default:
		return nil, text.Errorf("Ghost answered %s%s", res.Status, message)
	}
}

func (g *Ghost) List(ctx context.Context, since time.Time) ([]Item, error) {
	var items []Item
	for page := 1; page <= ghostMaxPages; page++ {
		reply, err := g.get(ctx, "", url.Values{
			"filter": {"published_at:>'" + since.UTC().Format("2006-01-02T15:04:05.000Z") + "'"},
			"order":  {"published_at asc"},
			"limit":  {strconv.Itoa(ghostPageSize)},
			"page":   {strconv.Itoa(page)},
		})
		if err != nil {
			return nil, err
		}
		for _, p := range reply.Posts {
			items = append(items, p.item())
		}
		if reply.Meta.Pagination.Next == 0 {
			return items, nil
		}
	}
	return items, nil
}

func (g *Ghost) Get(ctx context.Context, ref string) (Item, error) {
	path := ref + "/"
	if !ghostID.MatchString(ref) {
		if !ghostSlug.MatchString(ref) {
			return Item{}, text.Errorf("that is not a post id or slug")
		}
		path = "slug/" + url.PathEscape(ref) + "/"
	}
	return first(g.get(ctx, path, url.Values{}))
}

func (g *Ghost) Latest(ctx context.Context) (Item, error) {
	return first(g.get(ctx, "", url.Values{"limit": {"1"}, "order": {"published_at desc"}}))
}

func first(reply *ghostReply, err error) (Item, error) {
	if err != nil {
		return Item{}, err
	}
	if len(reply.Posts) == 0 {
		return Item{}, ErrGone
	}
	return reply.Posts[0].item(), nil
}

func (g *Ghost) Check(ctx context.Context) (text.Message, error) {
	item, err := g.Latest(ctx)
	if errors.Is(err, ErrGone) {
		return text.New("the key works and the blog has no posts yet"), nil
	}
	if err != nil {
		return text.Message{}, err
	}
	if !SameSite(g.base, item.URL) {
		return text.Message{}, text.Errorf("the blog's links point to %s, not to %s: use that address", siteOf(item.URL), g.base)
	}
	return found(item), nil
}

func found(item Item) text.Message {
	return text.New("latest post: %q (%s)", item.Title, item.PublishedAt.UTC().Format("2006-01-02 15:04 UTC"))
}

func (g *Ghost) Owns(link string) bool { return SameSite(g.base, link) }

func (g *Ghost) Every() time.Duration { return 2 * time.Minute }

func siteOf(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return "another site"
	}
	return u.Scheme + "://" + u.Host
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
