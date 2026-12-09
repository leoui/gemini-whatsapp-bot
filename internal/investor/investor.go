// Package investor fetches market data for /gm and /cl analysis.
// Tickers are validated with a strict regex and URL-escaped (the original
// interpolated user words straight into the Yahoo URL path).
// The original repo also committed a live Yahoo session cookie
// (yf_cookie.txt); no cookie is used or stored here.
package investor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

var tickerRe = regexp.MustCompile(`^[A-Z]{1,5}(\.[A-Z]{1,3})?$`)

var ErrBadTicker = errors.New("invalid ticker")

// ExtractTicker mirrors server.js heuristics but only returns validated symbols.
func ExtractTicker(q string) string {
	words := strings.FieldsFunc(q, func(r rune) bool { return strings.ContainsRune(" ,;:?-\n\t", r) })
	for _, w := range words {
		if u := strings.ToUpper(w); strings.HasSuffix(u, ".JK") && tickerRe.MatchString(u) {
			return u
		}
	}
	for _, w := range words {
		if w == strings.ToUpper(w) && tickerRe.MatchString(w) {
			return w
		}
	}
	return ""
}

type Quote struct {
	Symbol   string  `json:"symbol"`
	Currency string  `json:"currency"`
	Price    float64 `json:"price"`
	High52   float64 `json:"high52"`
	Low52    float64 `json:"low52"`
}

func FetchQuote(ctx context.Context, h *http.Client, ticker string) (*Quote, error) {
	if !tickerRe.MatchString(ticker) {
		return nil, ErrBadTicker
	}
	u := "https://query1.finance.yahoo.com/v8/finance/chart/" + url.PathEscape(ticker) + "?range=3mo&interval=1d"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; wabot)")
	resp, err := h.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("quote status %d", resp.StatusCode)
	}
	var out struct {
		Chart struct {
			Result []struct {
				Meta struct {
					Symbol             string  `json:"symbol"`
					Currency           string  `json:"currency"`
					RegularMarketPrice float64 `json:"regularMarketPrice"`
					FiftyTwoWeekHigh   float64 `json:"fiftyTwoWeekHigh"`
					FiftyTwoWeekLow    float64 `json:"fiftyTwoWeekLow"`
				} `json:"meta"`
			} `json:"result"`
		} `json:"chart"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&out); err != nil {
		return nil, err
	}
	if len(out.Chart.Result) == 0 {
		return nil, errors.New("no data")
	}
	m := out.Chart.Result[0].Meta
	return &Quote{m.Symbol, m.Currency, m.RegularMarketPrice, m.FiftyTwoWeekHigh, m.FiftyTwoWeekLow}, nil
}
