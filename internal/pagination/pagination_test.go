package pagination

import (
	"encoding/json"
	"net/url"
	"testing"
)

func TestParseOffsetClampingAndDefaults(t *testing.T) {
	cases := []struct {
		name       string
		rawQuery   string
		defLimit   int
		maxLimit   int
		wantLimit  int
		wantOffset int
	}{
		{"empty uses defaults", "", 30, 200, 30, 0},
		{"valid values", "limit=25&offset=50", 30, 200, 25, 50},
		{"zero limit falls back to default", "limit=0&offset=10", 30, 200, 30, 10},
		{"negative limit falls back to default", "limit=-5&offset=-3", 30, 200, 30, 0},
		{"limit above max clamped", "limit=9999&offset=5", 30, 200, 200, 5},
		{"non-numeric falls back safely", "limit=abc&offset=xyz", 30, 200, 30, 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q, err := url.ParseQuery(tc.rawQuery)
			if err != nil {
				t.Fatalf("ParseQuery: %v", err)
			}
			got := ParseOffset(q, tc.defLimit, tc.maxLimit)
			if got.Limit != tc.wantLimit || got.Offset != tc.wantOffset {
				t.Fatalf("ParseOffset(%q) = %+v, want {Limit:%d Offset:%d}", tc.rawQuery, got, tc.wantLimit, tc.wantOffset)
			}
		})
	}
}

func TestParseOffsetPrefixedFallback(t *testing.T) {
	q, _ := url.ParseQuery("limit=15&offset=5&decisions_limit=40&patterns_offset=12")
	decReq := ParseOffsetPrefixed(q, "decisions", 30, 200)
	if decReq.Limit != 40 || decReq.Offset != 5 {
		t.Fatalf("decisions req = %+v, want {40 5}", decReq)
	}
	patReq := ParseOffsetPrefixed(q, "patterns", 30, 200)
	if patReq.Limit != 15 || patReq.Offset != 12 {
		t.Fatalf("patterns req = %+v, want {15 12}", patReq)
	}
}

func TestParseCursor(t *testing.T) {
	q, _ := url.ParseQuery("limit=800&before_seq=42")
	got := ParseCursor(q, 80, 500)
	if got.Limit != 500 || got.BeforeSeq != 42 {
		t.Fatalf("ParseCursor = %+v, want {500 42}", got)
	}

	qNeg, _ := url.ParseQuery("limit=0&before_seq=-9")
	gotNeg := ParseCursor(qNeg, 80, 500)
	if gotNeg.Limit != 80 || gotNeg.BeforeSeq != 0 {
		t.Fatalf("ParseCursor neg = %+v, want {80 0}", gotNeg)
	}
}

func TestSliceOffsetEdgeCases(t *testing.T) {
	src := []string{"a", "b", "c", "d", "e"}

	p1 := SliceOffset(src, OffsetRequest{Limit: 2, Offset: 0})
	if len(p1.Items) != 2 || p1.Items[0] != "a" || p1.Items[1] != "b" {
		t.Fatalf("p1 items = %v", p1.Items)
	}
	if !p1.Meta.HasMore || p1.Meta.Total != 5 || p1.Meta.Limit != 2 || p1.Meta.Offset != 0 {
		t.Fatalf("p1 meta = %+v", p1.Meta)
	}

	pLast := SliceOffset(src, OffsetRequest{Limit: 2, Offset: 4})
	if len(pLast.Items) != 1 || pLast.Items[0] != "e" || pLast.Meta.HasMore {
		t.Fatalf("pLast = %+v", pLast)
	}

	pPast := SliceOffset(src, OffsetRequest{Limit: 2, Offset: 10})
	if pPast.Items == nil || len(pPast.Items) != 0 || pPast.Meta.HasMore || pPast.Meta.Total != 5 {
		t.Fatalf("pPast = %+v", pPast)
	}

	// Ensure JSON encodes empty slice as [] not null
	raw, err := json.Marshal(pPast)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if string(raw) != `{"items":[],"page":{"total":5,"limit":2,"offset":10,"has_more":false}}` {
		t.Fatalf("unexpected JSON: %s", string(raw))
	}
}

func TestBuildCursorMeta(t *testing.T) {
	m1 := BuildCursorMeta(200, 80, 0, 121, true)
	if !m1.HasMore || m1.NextBeforeSeq != 121 || m1.BeforeSeq != 0 || m1.Total != 200 {
		t.Fatalf("m1 = %+v", m1)
	}
	m2 := BuildCursorMeta(50, 80, 121, 1, false)
	if m2.HasMore || m2.NextBeforeSeq != 0 || m2.BeforeSeq != 121 {
		t.Fatalf("m2 = %+v", m2)
	}
}
