// Package ticketfeed offers tickets from any program that answers a GET with whatnow's own ticket
// JSON: the {tickets, more} body that `whatnow jira push` sends. When the user saves a details
// address, it also looks up live text for ticket keys with one POST.
package ticketfeed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jameynakama/whatnow/internal/integrations"
)

// maxResults caps a pull, as every ticket integration's does.
const maxResults = 50

// maxBody bounds the answer. Fifty tickets with long notes stay far below it, and the server
// shouldn't hold a feed that never ends in memory.
const maxBody = 8 << 20

const (
	// detailsTimeout bounds a lookup, which runs before a model call that a user waits on.
	detailsTimeout = 5 * time.Second
	// maxDetailsBody bounds a details answer. Fifty texts at the cap need about 60 KB, so a larger
	// answer is a broken server, which shouldn't be held in memory on every chat reply.
	maxDetailsBody = 1 << 20
	// maxDetailsText caps one text, so fifty of them keep the AI context small.
	maxDetailsText = 300
)

// words are the sentences of a request's failures. They name what the request was for, so the feed
// and the details request share the code that picks one.
type words struct {
	notAURL     error
	unreachable error
	// slow is a timeout, which means the server is running but slow, so it doesn't ask whether the
	// server is running.
	slow       error
	tooLarge   error
	unreadable error
	rejected   error
	// needsToken is a 401 to a request that carried no token, so there was none to reject.
	needsToken error
	// answered starts the sentence for any other non-200 status, which follows it.
	answered string
}

var feedWords = words{
	notAURL:     errors.New("that address isn't a URL, such as http://localhost:8080/tickets"),
	unreachable: errors.New("Can't reach the ticket feed — is it running?"),
	slow:        errors.New("The ticket feed took over 30 seconds — try again"),
	tooLarge:    errors.New("The ticket feed's response was too large to read"),
	unreadable:  errors.New("couldn't read the ticket feed's answer — is the address right?"),
	rejected:    errors.New("The ticket feed rejected the token"),
	needsToken:  errors.New("The ticket feed needs a token"),
	answered:    "The ticket feed answered",
}

var detailsWords = words{
	notAURL:     errors.New("the details address isn't a URL, such as http://localhost:8080/ticket-details"),
	unreachable: errors.New("Can't reach the ticket details address — is it running?"),
	slow:        errors.New("The ticket details took over 5 seconds"),
	tooLarge:    errors.New("The ticket details answer was too large to read"),
	unreadable:  errors.New("couldn't read the ticket details answer — is the address right?"),
	rejected:    errors.New("The ticket details address rejected the token"),
	needsToken:  errors.New("The ticket details address needs a token"),
	answered:    "The ticket details address answered",
}

// Feed is the Ticket feed integration.
type Feed struct {
	client *http.Client
}

var (
	_ integrations.Detailer  = (*Feed)(nil)
	_ integrations.Refresher = (*Feed)(nil)
)

// New returns the integration. A nil client means one that gives up after 30 seconds. The feed
// never follows a redirect, which would send the address, and any secret in its path, to the next
// server as the Referer, so a redirect reads as any other non-200 answer. New uses a copy of the
// client, since hosted whatnow shares one with integrations that do follow redirects.
func New(client *http.Client) *Feed {
	own := http.Client{Timeout: 30 * time.Second}
	if client != nil {
		own = *client
	}
	own.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Feed{client: &own}
}

func (*Feed) ID() string                { return "ticketfeed" }
func (*Feed) Name() string              { return "Ticket feed" }
func (*Feed) Pulls() integrations.Pulls { return integrations.PullsTickets }

// Fields keeps both addresses a secret, as a calendar's iCal address is, since a feed can carry its
// token in its path. Only the address is required, so a feed pulls without details.
func (*Feed) Fields() []integrations.Field {
	return []integrations.Field{
		{Key: "url", Label: "Address", Kind: integrations.Secret, Required: true, Help: "Where your feed answers, such as http://localhost:8080/tickets"},
		{Key: "token", Label: "Token", Kind: integrations.Secret, Help: "Optional: sent as a Bearer token"},
		{Key: "details_url", Label: "Details address", Kind: integrations.Secret, Help: "Optional: where whatnow asks for live ticket details while the Ticket feed is on, such as http://localhost:8080/ticket-details"},
	}
}

// Pull reads the feed. The window is ignored: a ticket isn't for a day.
func (f *Feed) Pull(ctx context.Context, cfg integrations.Config, _, _ time.Time) []integrations.Source {
	src := integrations.Source{Label: "Ticket feed"}
	src.Tickets, src.More, src.Err = f.fetch(ctx, cfg.Values["url"], cfg.Values["token"])
	if len(src.Tickets) > maxResults {
		src.Tickets = src.Tickets[:maxResults]
	}
	return []integrations.Source{src}
}

// Refresh lists every ticket the feed answers with, past the pick list's cap. It fails for every
// cause that fails a pull.
func (f *Feed) Refresh(ctx context.Context, cfg integrations.Config) ([]integrations.Ticket, error) {
	tickets, _, err := f.fetch(ctx, cfg.Values["url"], cfg.Values["token"])
	return tickets, err
}

// answer is a feed's 200. Tickets is a pointer so that JSON without the array, such as another
// program's answer at a wrong address, isn't read as an empty feed.
type answer struct {
	Tickets *[]integrations.Ticket `json:"tickets"`
	More    int                    `json:"more"`
}

// fetch returns the feed's tickets, checked and deduped but not cut, and how many more there were
// than the first maxResults of them. Its errors never wrap the URL parser's or the client's, which
// repeat the address, and hide whatever the feed echoes of the token, the address, or its path.
func (f *Feed) fetch(ctx context.Context, addr, token string) ([]integrations.Ticket, int, error) {
	req, err := newRequest(ctx, http.MethodGet, addr, token, nil, feedWords)
	if err != nil {
		return nil, 0, err
	}
	hide := redactor(req.URL, addr, token)
	body, err := f.exchange(req, token, maxBody, hide, feedWords)
	if err != nil {
		return nil, 0, err
	}
	var res answer
	if err := json.Unmarshal(body, &res); err != nil || res.Tickets == nil {
		return nil, 0, feedWords.unreadable
	}
	// Every ticket is checked before the dedupe, so a bad one past the cap or behind a repeated key
	// still fails the answer.
	for _, tk := range *res.Tickets {
		if err := integrations.CheckTicket(tk); err != nil {
			// The check's words name the ticket's key, which the feed chose.
			return nil, 0, errors.New(hide(err.Error()))
		}
	}
	tickets := dedupe(*res.Tickets)
	overflow := max(len(tickets)-maxResults, 0)
	more := max(res.More, 0)
	// A total too large for an int would wrap negative. It's unreadable, as a more too large to
	// decode already is.
	if more > math.MaxInt-overflow {
		return nil, 0, feedWords.unreadable
	}
	return tickets, overflow + more, nil
}

// newRequest builds a request for JSON to addr that carries the token, if there is one. Its error
// is w's notAURL, never the URL parser's, which repeats the address.
func newRequest(ctx context.Context, method, addr, token string, body io.Reader, w words) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, addr, body)
	if err != nil || req.URL.Scheme == "" || req.URL.Host == "" {
		return nil, w.notAURL
	}
	// The client would send a user and password in the address as Basic auth, but a feed's only
	// credential is its token.
	req.URL.User = nil
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req, nil
}

// exchange sends req and returns the body of a 200, read through at most limit bytes. Every other
// outcome is an error in w's sentences. It passes the words that the server chose through hide.
func (f *Feed) exchange(req *http.Request, token string, limit int, hide func(string) string, w words) ([]byte, error) {
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, w.failed(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return nil, w.failed(err)
	}
	if len(body) > limit {
		return nil, w.tooLarge
	}
	if resp.StatusCode == http.StatusOK {
		return body, nil
	}
	var bad struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &bad) == nil {
		if msg := strings.TrimSpace(bad.Error); msg != "" {
			return nil, errors.New(hide(msg))
		}
	}
	if resp.StatusCode == http.StatusUnauthorized {
		if token != "" {
			return nil, w.rejected
		}
		return nil, w.needsToken
	}
	return nil, fmt.Errorf("%s %d", w.answered, resp.StatusCode)
}

// failed is the error for a request or a read that got no whole answer.
func (w words) failed(err error) error {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return w.slow
	}
	return w.unreachable
}

type detail struct {
	Key  string `json:"key"`
	Text string `json:"text"`
}

// Details asks the details address for the text of each key, in one POST. It returns
// ErrNoDetails while no details address is saved. The result's keys are trimmed and upper-cased,
// and a key with no entry, or a blank one, is left out. Its errors follow fetch's rules.
func (f *Feed) Details(ctx context.Context, cfg integrations.Config, keys []string) (map[string]string, error) {
	addr, token := cfg.Values["details_url"], cfg.Values["token"]
	if strings.TrimSpace(addr) == "" {
		return nil, integrations.ErrNoDetails
	}
	if len(keys) == 0 {
		return map[string]string{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, detailsTimeout)
	defer cancel()
	// A list of strings always marshals.
	payload, _ := json.Marshal(struct {
		Keys []string `json:"keys"`
	}{keys})
	req, err := newRequest(ctx, http.MethodPost, addr, token, bytes.NewReader(payload), detailsWords)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	body, err := f.exchange(req, token, maxDetailsBody, redactor(req.URL, addr, token), detailsWords)
	if err != nil {
		return nil, err
	}
	// Details is a pointer so that JSON without the array, such as the feed's own answer at a wrong
	// address, isn't read as a server with nothing to say.
	var res struct {
		Details *[]detail `json:"details"`
	}
	if err := json.Unmarshal(body, &res); err != nil || res.Details == nil {
		return nil, detailsWords.unreadable
	}
	return match(keys, *res.Details), nil
}

// match keeps the text of the first entry for each key that was asked for. It ignores an entry for
// any other key and every later entry for a matched one, so a server's odd entry costs no other
// key its text.
func match(keys []string, entries []detail) map[string]string {
	asked := map[string]bool{}
	for _, k := range keys {
		if k = normalKey(k); k != "" {
			asked[k] = true
		}
	}
	found := map[string]string{}
	for _, e := range entries {
		k := normalKey(e.Key)
		if !asked[k] {
			continue
		}
		delete(asked, k)
		if text := oneLine(e.Text); text != "" {
			found[k] = text
		}
	}
	return found
}

func normalKey(key string) string { return strings.ToUpper(strings.TrimSpace(key)) }

// oneLine turns every run of whitespace into one space, so a text can't start a line of its own in
// the AI context, and cuts a text over maxDetailsText characters to its first 299 and "…".
func oneLine(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(text) <= maxDetailsText {
		return text
	}
	return string([]rune(text)[:maxDetailsText-1]) + "…"
}

// redactor returns a function that replaces every copy of the token, the address, and the
// address's path with "…" in words the feed chose, which could echo what it was sent. A feed may
// echo its path with the query, as sent, or decoded, so each form is replaced. A path of just "/"
// holds no secret, and replacing it would mangle the words.
func redactor(u *url.URL, addr, token string) func(string) string {
	secrets := []string{token, addr}
	for _, p := range []string{u.RequestURI(), u.EscapedPath(), u.Path} {
		if len(p) > 1 {
			secrets = append(secrets, p)
		}
	}
	// Replacing "" would put "…" between every rune.
	secrets = slices.DeleteFunc(secrets, func(s string) bool { return s == "" })
	// Longest first, so a secret inside another, such as a token in the path or a path in the
	// address, is hidden whole with it rather than leaving the rest of the other one showing.
	slices.SortFunc(secrets, func(a, b string) int { return len(b) - len(a) })
	return func(text string) string {
		for _, s := range secrets {
			text = strings.ReplaceAll(text, s, "…")
		}
		return text
	}
}

// dedupe keeps the first ticket for each key, compared trimmed and upper-cased as a ticket's key is
// to a task's ref, in the feed's order.
func dedupe(tickets []integrations.Ticket) []integrations.Ticket {
	kept := []integrations.Ticket{}
	seen := map[string]bool{}
	for _, tk := range tickets {
		key := normalKey(tk.Key)
		if seen[key] {
			continue
		}
		seen[key] = true
		kept = append(kept, tk)
	}
	return kept
}
