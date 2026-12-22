// Package pagination provides a uniform, zero-dependency pagination contract
// shared across Tether's SQLite queries, in-memory list slices, and HTTP APIs.
//
// Two modes are supported:
//   - Offset pagination (limit + offset) for sorted collections.
//   - Backward cursor pagination (limit + before_seq) for append-only timelines.
package pagination

import (
	"net/url"
	"strconv"
	"strings"
)

// OffsetRequest holds normalized offset-based pagination parameters.
type OffsetRequest struct {
	Limit  int
	Offset int
}

// OffsetMeta is the standard JSON metadata returned with offset-paginated lists.
type OffsetMeta struct {
	Total   int  `json:"total"`
	Limit   int  `json:"limit"`
	Offset  int  `json:"offset"`
	HasMore bool `json:"has_more"`
}

// OffsetPage pairs a slice of items with its OffsetMeta.
type OffsetPage[T any] struct {
	Items []T        `json:"items"`
	Meta  OffsetMeta `json:"page"`
}

// CursorRequest holds normalized backward keyset pagination parameters.
// BeforeSeq == 0 requests the newest page.
type CursorRequest struct {
	Limit     int
	BeforeSeq int
}

// CursorMeta is the standard JSON metadata returned with cursor-paginated timelines.
type CursorMeta struct {
	Total         int  `json:"total"`
	Limit         int  `json:"limit"`
	BeforeSeq     int  `json:"before_seq,omitempty"`
	NextBeforeSeq int  `json:"next_before_seq,omitempty"`
	HasMore       bool `json:"has_more"`
}

// CursorPage pairs chronologically ordered items with its CursorMeta.
type CursorPage[T any] struct {
	Items []T        `json:"items"`
	Meta  CursorMeta `json:"page"`
}

// ClampLimit normalizes limit to [1, maxLimit], falling back to defaultLimit when <= 0.
func ClampLimit(limit, defaultLimit, maxLimit int) int {
	if defaultLimit <= 0 {
		defaultLimit = 50
	}
	if maxLimit < defaultLimit {
		maxLimit = defaultLimit
	}
	if limit <= 0 {
		return defaultLimit
	}
	if limit > maxLimit {
		return maxLimit
	}
	return limit
}

// NormalizeOffset clamps negative offsets to 0.
func NormalizeOffset(offset int) int {
	if offset < 0 {
		return 0
	}
	return offset
}

// NormalizeOffsetRequest returns a normalized copy of req using defaultLimit and maxLimit.
func NormalizeOffsetRequest(req OffsetRequest, defaultLimit, maxLimit int) OffsetRequest {
	return OffsetRequest{
		Limit:  ClampLimit(req.Limit, defaultLimit, maxLimit),
		Offset: NormalizeOffset(req.Offset),
	}
}

// NormalizeCursorRequest returns a normalized copy of req using defaultLimit and maxLimit.
func NormalizeCursorRequest(req CursorRequest, defaultLimit, maxLimit int) CursorRequest {
	before := req.BeforeSeq
	if before < 0 {
		before = 0
	}
	return CursorRequest{
		Limit:     ClampLimit(req.Limit, defaultLimit, maxLimit),
		BeforeSeq: before,
	}
}

// ParseOffset reads limit and offset query parameters with safe defaults and clamping.
func ParseOffset(q url.Values, defaultLimit, maxLimit int) OffsetRequest {
	return ParseOffsetPrefixed(q, "", defaultLimit, maxLimit)
}

// ParseOffsetPrefixed reads "<prefix>_limit"/"<prefix>_offset" (when prefix != ""),
// falling back to unprefixed "limit"/"offset" if the prefixed keys are absent.
func ParseOffsetPrefixed(q url.Values, prefix string, defaultLimit, maxLimit int) OffsetRequest {
	limitVal := parseQueryInt(q, prefix, "limit")
	offsetVal := parseQueryInt(q, prefix, "offset")
	return NormalizeOffsetRequest(OffsetRequest{
		Limit:  limitVal,
		Offset: offsetVal,
	}, defaultLimit, maxLimit)
}

// ParseCursor reads limit and before_seq query parameters with safe defaults and clamping.
func ParseCursor(q url.Values, defaultLimit, maxLimit int) CursorRequest {
	limitVal := parseQueryInt(q, "", "limit")
	beforeVal := parseQueryInt(q, "", "before_seq")
	return NormalizeCursorRequest(CursorRequest{
		Limit:     limitVal,
		BeforeSeq: beforeVal,
	}, defaultLimit, maxLimit)
}

func parseQueryInt(q url.Values, prefix, key string) int {
	if q == nil {
		return 0
	}
	raw := ""
	if prefix != "" {
		raw = strings.TrimSpace(q.Get(prefix + "_" + key))
	}
	if raw == "" {
		raw = strings.TrimSpace(q.Get(key))
	}
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0
	}
	return n
}

// NewOffsetMeta builds an OffsetMeta with consistent HasMore semantics.
func NewOffsetMeta(total, limit, offset, returned int) OffsetMeta {
	if total < 0 {
		total = 0
	}
	if limit < 0 {
		limit = 0
	}
	if offset < 0 {
		offset = 0
	}
	if returned < 0 {
		returned = 0
	}
	return OffsetMeta{
		Total:   total,
		Limit:   limit,
		Offset:  offset,
		HasMore: returned > 0 && offset+returned < total,
	}
}

// BuildCursorMeta builds a CursorMeta, populating NextBeforeSeq only when HasMore is true.
func BuildCursorMeta(total, limit, beforeSeq, oldestReturnedSeq int, hasMore bool) CursorMeta {
	if total < 0 {
		total = 0
	}
	if limit < 0 {
		limit = 0
	}
	if beforeSeq < 0 {
		beforeSeq = 0
	}
	meta := CursorMeta{
		Total:     total,
		Limit:     limit,
		BeforeSeq: beforeSeq,
		HasMore:   hasMore,
	}
	if hasMore && oldestReturnedSeq > 0 {
		meta.NextBeforeSeq = oldestReturnedSeq
	}
	return meta
}

// NonNilSlice returns a non-nil slice so JSON encoding always yields [] instead of null.
func NonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// SliceOffset paginates an already-ordered in-memory slice safely.
func SliceOffset[T any](items []T, req OffsetRequest) OffsetPage[T] {
	total := len(items)
	offset := NormalizeOffset(req.Offset)
	limit := req.Limit
	if limit <= 0 {
		limit = total
		if limit == 0 {
			limit = 1
		}
	}
	if offset >= total {
		return OffsetPage[T]{
			Items: []T{},
			Meta:  NewOffsetMeta(total, limit, offset, 0),
		}
	}
	end := offset + limit
	if end > total {
		end = total
	}
	pageItems := make([]T, end-offset)
	copy(pageItems, items[offset:end])
	return OffsetPage[T]{
		Items: pageItems,
		Meta:  NewOffsetMeta(total, limit, offset, len(pageItems)),
	}
}
