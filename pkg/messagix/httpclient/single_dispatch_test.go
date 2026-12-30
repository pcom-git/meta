package httpclient

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"go.mau.fi/mautrix-meta/pkg/messagix/types"
)

type singleDispatchTransport func(*http.Request) (*http.Response, error)

func (f singleDispatchTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSingleDispatchNoRetryOrProxyRotation(t *testing.T) {
	for _, tc := range []struct {
		status  int
		body    string
		limited bool
	}{
		{0, "", false}, {503, "", false}, {429, "", true}, {200, `{"status":"fail","error_type":"rate_limit_error"}`, true},
		{200, `{"status":"ok","message":"rate_limited"}`, false},
	} {
		calls := 0
		c := &HTTPClient{HTTP: &http.Client{Transport: singleDispatchTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			if tc.status == 0 {
				return nil, io.ErrUnexpectedEOF
			}
			return &http.Response{StatusCode: tc.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})}}
		c.SetSingleDispatch(true)
		c.GetNewProxy = func(context.Context, string) (string, error) {
			t.Fatal("rotated proxy for single request")
			return "", nil
		}
		_, _, err := c.MakeRequest(t.Context(), "https://example.invalid/action", http.MethodPost, http.Header{}, nil, types.NONE)
		if calls != 1 || errors.Is(err, ErrRateLimited) != tc.limited || (err == nil) != (tc.status == 200 && !tc.limited) {
			t.Fatalf("status=%d attempts=%d error=%v", tc.status, calls, err)
		}
	}
}
