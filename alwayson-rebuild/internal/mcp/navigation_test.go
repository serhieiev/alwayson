package mcp

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rs/zerolog"
)

func TestBrowserNavigationToMCPOpensWorkspace(t *testing.T) {
	s, err := Listen(t.Context(), "127.0.0.1:0", "alwayson-reader", Sources{}, http.NotFoundHandler(), zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, tc := range []struct {
		mode string
		code int
	}{
		{"navigate", http.StatusSeeOther},
		{"cors", http.StatusMethodNotAllowed},
	} {
		req := httptest.NewRequest(http.MethodGet, "/mcp", nil)
		req.Header.Set("Sec-Fetch-Mode", tc.mode)
		w := httptest.NewRecorder()
		s.Handler.ServeHTTP(w, req)
		if w.Code != tc.code || (tc.mode == "navigate" && w.Header().Get("Location") != "/") {
			t.Errorf("%s: HTTP %d Location %q", tc.mode, w.Code, w.Header().Get("Location"))
		}
	}
}
