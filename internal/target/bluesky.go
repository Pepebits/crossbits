package target

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Pepebits/crossbits/internal/recipe"
	"github.com/Pepebits/crossbits/internal/safehttp"
	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/text"
	"github.com/Pepebits/crossbits/internal/vault"
)

const (
	BlueskyAPI = "https://bsky.social"

	blueskyPosts    = "app.bsky.feed.post"
	blueskyMaxImage = 1000000 // of the image in a link card
)

var (
	blueskyHandle   = regexp.MustCompile(`^@([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]([a-z0-9-]*[a-z0-9])?$`)
	blueskyPassword = regexp.MustCompile(`^[a-z0-9]{4}(-[a-z0-9]{4}){3}$`)
)

// Bluesky posts in one account with an app password.
type Bluesky struct {
	api
	base   string
	handle string
}

func NewBluesky(client *safehttp.Client, base, address string) *Bluesky {
	return &Bluesky{api: api{http: client, name: "Bluesky", describe: blueskyError}, base: base, handle: strings.TrimPrefix(address, "@")}
}

func blueskyError(b []byte) string {
	var e struct{ Error, Message string }
	json.Unmarshal(b, &e)
	return strings.Trim(e.Error+": "+e.Message, ": ")
}

// BlueskyAddress returns a handle as @name.bsky.social.
func BlueskyAddress(handle string) (string, error) {
	handle = "@" + strings.ToLower(strings.TrimPrefix(handle, "@"))
	if len(handle) > 254 || !blueskyHandle.MatchString(handle) {
		return "", text.Errorf("the account must look like @name.bsky.social")
	}
	return handle, nil
}

func (b *Bluesky) Limits() Limits { return Limits{MaxChars: 300, PerDay: 20} }

func (b *Bluesky) DefaultTemplate() recipe.Template { return "{title}\n\n{url}" }

func (b *Bluesky) Render(item source.Item, tpl recipe.Template) (Post, error) {
	out, err := tpl.Render(item, b.Limits().MaxChars, verbatim)
	return Post{Text: out, Item: item}, err
}

func (b *Bluesky) Preview(post Post) string { return plainHTML(post.Text) }

type blueskySession struct {
	Token  string `json:"accessJwt"`
	DID    string `json:"did"`
	Handle string `json:"handle"`
	Active *bool  `json:"active"`
	Status string `json:"status"`
}

func (b *Bluesky) login(ctx context.Context, password vault.Secret) (s blueskySession, err error) {
	// The password of the account opens everything, so only an app password is accepted.
	if !blueskyPassword.MatchString(password.Reveal()) {
		return s, &Error{Outcome: Rejected, Err: text.Errorf("a Bluesky app password looks like xxxx-xxxx-xxxx-xxxx (the password of the account is not valid here)")}
	}
	err = b.do(ctx, safehttp.Request{Method: http.MethodPost, URL: b.base + "/xrpc/com.atproto.server.createSession",
		Body: body(map[string]string{"identifier": b.handle, "password": password.Reveal()})}, false, &s)
	if err == nil && s.Active != nil && !*s.Active {
		err = &Error{Outcome: Rejected, Err: text.Errorf("the Bluesky account is not active: %s", s.Status)}
	}
	return s, err
}

func (b *Bluesky) Publish(ctx context.Context, cred vault.Secret, post Post) (Result, error) {
	session, err := b.login(ctx, cred)
	if err != nil {
		return Result{}, err
	}
	auth := map[string]string{"Authorization": "Bearer " + session.Token}
	key := blueskyKey(post)
	done := Result{ID: key, URL: "https://bsky.app/profile/" + url.PathEscape(session.Handle) + "/post/" + key}

	// The key of a post only depends on what is published, so one that went out without us knowing is found here.
	var old struct {
		URI string `json:"uri"`
	}
	err = b.do(ctx, safehttp.Request{Method: http.MethodGet, Header: auth, URL: b.base + "/xrpc/com.atproto.repo.getRecord?" +
		url.Values{"repo": {session.DID}, "collection": {blueskyPosts}, "rkey": {key}}.Encode()}, false, &old)
	if err == nil && old.URI != "" {
		return done, nil
	}
	if err != nil && !b.refused(err, http.StatusBadRequest) {
		return Result{}, err
	}

	record := map[string]any{"$type": blueskyPosts, "text": post.Text, "createdAt": time.Now().UTC().Format("2006-01-02T15:04:05.000Z")}
	if facets := blueskyFacets(post.Text); len(facets) > 0 {
		record["facets"] = facets
	}
	if post.Item.URL != "" {
		card := map[string]any{"uri": post.Item.URL, "title": post.Item.Title, "description": recipe.Shorten(post.Item.Excerpt, 300)}
		if thumb := b.image(ctx, auth["Authorization"], post.Item.Image); thumb != nil {
			card["thumb"] = thumb
		}
		record["embed"] = map[string]any{"$type": "app.bsky.embed.external", "external": card}
	}
	var made struct {
		URI string `json:"uri"`
	}
	err = b.do(ctx, safehttp.Request{Method: http.MethodPost, Header: map[string]string{"Authorization": auth["Authorization"]},
		URL: b.base + "/xrpc/com.atproto.repo.createRecord", Body: body(map[string]any{
			"repo": session.DID, "collection": blueskyPosts, "rkey": key, "record": record,
		})}, true, &made)
	if err != nil {
		return Result{}, err
	}
	return done, nil
}

// image uploads the picture of a post for its card. Without one, the card goes out all the same.
func (b *Bluesky) image(ctx context.Context, auth, link string) json.RawMessage {
	if link == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	// Ghost keeps smaller copies of its pictures. The whole one is often too large for a card.
	for _, u := range []string{strings.Replace(link, "/content/images/", "/content/images/size/w1200/", 1), link} {
		res, err := b.http.Do(ctx, safehttp.Request{Method: http.MethodGet, URL: u, MaxBody: blueskyMaxImage})
		if err != nil || res.Status != http.StatusOK {
			continue
		}
		kind := http.DetectContentType(res.Body)
		if kind != "image/jpeg" && kind != "image/png" && kind != "image/webp" {
			continue
		}
		var up struct {
			Blob json.RawMessage `json:"blob"`
		}
		if b.do(ctx, safehttp.Request{Method: http.MethodPost, URL: b.base + "/xrpc/com.atproto.repo.uploadBlob", Body: res.Body,
			Header: map[string]string{"Authorization": auth, "Content-Type": kind}}, false, &up) == nil {
			return up.Blob
		}
		return nil
	}
	return nil
}

func (b *Bluesky) Check(ctx context.Context, cred vault.Secret) (text.Message, error) {
	session, err := b.login(ctx, cred)
	if err != nil {
		return text.Message{}, err
	}
	return text.New("@%s can post on %s", session.Handle, b.name), nil
}

type blueskyFacet struct {
	Index struct {
		Start int `json:"byteStart"`
		End   int `json:"byteEnd"`
	} `json:"index"`
	Features []map[string]string `json:"features"`
}

// blueskyFacets marks the links and the hashtags, because Bluesky does not look for them. It counts bytes.
func blueskyFacets(s string) (out []blueskyFacet) {
	add := func(start, end int, feature map[string]string) {
		var f blueskyFacet
		f.Index.Start, f.Index.End, f.Features = start, end, []map[string]string{feature}
		out = append(out, f)
	}
	for _, m := range plainURL.FindAllStringIndex(s, -1) {
		add(m[0], m[1], map[string]string{"$type": "app.bsky.richtext.facet#link", "uri": s[m[0]:m[1]]})
	}
	for _, m := range hashtag.FindAllStringSubmatchIndex(s, -1) {
		if tag := s[m[4]+1 : m[5]]; len([]rune(tag)) <= 64 {
			add(m[4], m[5], map[string]string{"$type": "app.bsky.richtext.facet#tag", "tag": tag})
		}
	}
	return out
}

// blueskyKey is a TID (https://atproto.com/specs/tid): 53 bits of microseconds and 10 more. The time is the
// one of the item, and what tells apart two items of the same moment comes from the delivery.
func blueskyKey(post Post) string {
	h := fnv.New64a()
	h.Write([]byte(post.Key))
	sum := h.Sum64()
	at := post.Item.PublishedAt
	if at.Unix() < 0 {
		at = time.Unix(0, 0)
	}
	n := (uint64(at.UnixMilli())*1000+sum%1000)<<10 | sum>>54
	const digits = "234567abcdefghijklmnopqrstuvwxyz"
	key := make([]byte, 13)
	for i := len(key) - 1; i >= 0; i-- {
		key[i], n = digits[n&31], n>>5
	}
	return string(key)
}
