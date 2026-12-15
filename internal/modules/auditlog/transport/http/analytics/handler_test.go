package analytics

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	contract "github.com/dujiao-next/internal/modules/auditlog/contract/analytics"
	"github.com/dujiao-next/internal/platform/http/response"

	"github.com/gin-gonic/gin"
)

type stubReader struct{ query contract.Query }

func (r *stubReader) Customers(_ context.Context, q contract.Query) (contract.CustomerResult, error) {
	r.query = q
	return contract.CustomerResult{}, nil
}

func (r *stubReader) Risks(_ context.Context, q contract.Query) (contract.RiskResult, error) {
	r.query = q
	return contract.RiskResult{}, contract.ErrInvalidQuery
}

func TestAnalysisRoutes(t *testing.T) {
	engine := gin.New()
	reader := &stubReader{}
	RegisterAdminRoutes(engine, reader)
	get := func(path string, want int) {
		t.Helper()
		out := httptest.NewRecorder()
		engine.ServeHTTP(out, httptest.NewRequest("GET", path, nil))
		var res response.Response
		if err := json.Unmarshal(out.Body.Bytes(), &res); err != nil || res.StatusCode != want {
			t.Fatalf("%s: %s", path, out.Body.String())
		}
	}
	get("/customer-activity?from=2026-01-01&to=2026-03-31&keyword=%20abc%20&page=2&segment=buyer", 0)
	q := reader.query
	if q.From.UTC().Format(time.RFC3339) != "2025-12-31T16:00:00Z" || q.To.UTC().Format(time.RFC3339) != "2026-03-31T16:00:00Z" || q.Keyword != "abc" || q.Page != 2 || q.Segment != "buyer" {
		t.Fatal(q)
	}
	for _, query := range []string{"from=2026-01-01", "to=2026-01-01", "from=2026-01-01&to=2026-04-01", "from=2026-02-29&to=2026-03-01", "from=2026-01-02&to=2026-01-01", "page_size=101"} {
		get("/customer-activity?"+query, response.CodeBadRequest)
	}
	get("/customer-activity", 0)
	if reader.query.To.Sub(reader.query.From) != 30*24*time.Hour {
		t.Fatal(reader.query)
	}
	get("/login-risks?segment=unknown", response.CodeBadRequest)
	if reader.query.To.Sub(reader.query.From) != 7*24*time.Hour {
		t.Fatal(reader.query)
	}
}
