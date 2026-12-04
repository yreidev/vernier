package admin

import (
	"context"
	"errors"
	"github.com/yreidev/vernier/internal/admin/gen"
	"strings"
)

func (s *Server) ListActiveSessions(_ context.Context, _ gen.ListActiveSessionsRequestObject) (gen.ListActiveSessionsResponseObject, error) {
	items := make([]gen.ActiveSessionView, 0)
	if s.sessions != nil {
		sessions := s.sessions.ListActive(s.nowFn())
		items = make([]gen.ActiveSessionView, 0, len(sessions))
		for _, sess := range sessions {
			kind := gen.PrefixAffinity
			if sess.Kind == string(gen.ResponsePin) {
				kind = gen.ResponsePin
			}
			items = append(items, gen.ActiveSessionView{
				Fingerprint:  sess.Fingerprint,
				Kind:         kind,
				Vendor:       sess.Vendor,
				Model:        sess.Model,
				UpstreamId:   sess.UpstreamID,
				UpstreamName: sess.UpstreamName,
				KeyId:        sess.KeyID,
				KeyName:      sess.KeyName,
				Hits:         int(sess.Hits),
				IdleSeconds:  int(sess.IdleSeconds),
				EstRetention: sess.EstRetention,
				LastSeenAt:   sess.LastSeenAt,
			})
		}
	}
	return gen.ListActiveSessions200JSONResponse{Items: items}, nil
}

func (s *Server) ClearActiveSessions(_ context.Context, request gen.ClearActiveSessionsRequestObject) (gen.ClearActiveSessionsResponseObject, error) {
	if s.sessions != nil {
		s.sessions.Clear(
			strings.TrimSpace(derefString(request.Params.KeyId)),
			strings.TrimSpace(derefString(request.Params.Fingerprint)),
		)
	}
	return gen.ClearActiveSessions204Response{}, nil
}

// --- Request Logs ---

func (s *Server) ListRequestLogs(ctx context.Context, request gen.ListRequestLogsRequestObject) (gen.ListRequestLogsResponseObject, error) {
	page := 1
	if request.Params.Page != nil && *request.Params.Page > 0 {
		page = *request.Params.Page
	}
	pageSize := 30
	if request.Params.PageSize != nil && *request.Params.PageSize > 0 {
		pageSize = *request.Params.PageSize
	}
	if pageSize > 200 {
		pageSize = 200
	}

	status := ""
	if request.Params.Status != nil {
		status = string(*request.Params.Status)
	}

	filter := LogFilter{
		Page:          page,
		PageSize:      pageSize,
		Status:        status,
		Protocol:      strings.TrimSpace(derefString(request.Params.Protocol)),
		Operation:     strings.TrimSpace(derefString(request.Params.Operation)),
		Model:         strings.TrimSpace(derefString(request.Params.Model)),
		GroupID:       strings.TrimSpace(derefString(request.Params.GroupId)),
		UpstreamID:    strings.TrimSpace(derefString(request.Params.UpstreamId)),
		UpstreamKeyID: strings.TrimSpace(derefString(request.Params.KeyId)),
		ClientKeyID:   strings.TrimSpace(derefString(request.Params.ClientKeyId)),
		ErrorClass:    strings.TrimSpace(derefString(request.Params.ErrorClass)),
		Query:         strings.TrimSpace(derefString(request.Params.Q)),
	}

	logs, total, err := s.store.ListRequestLogs(ctx, filter)
	if err != nil {
		return nil, err
	}
	items := make([]gen.RequestLogSummary, 0, len(logs))
	for i := range logs {
		items = append(items, toRequestLogSummary(&logs[i]))
	}
	return gen.ListRequestLogs200JSONResponse{
		Items:    items,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	}, nil
}

func (s *Server) GetRequestLogDetail(ctx context.Context, request gen.GetRequestLogDetailRequestObject) (gen.GetRequestLogDetailResponseObject, error) {
	logRec, err := s.store.GetRequestLog(ctx, request.LogId)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return gen.GetRequestLogDetail404JSONResponse{ErrorResponseJSONResponse: apiErr("not_found", "request log not found")}, nil
		}
		return nil, err
	}

	return gen.GetRequestLogDetail200JSONResponse{
		Summary:      toRequestLogSummary(logRec),
		RequestShape: toRequestShapeSummary(logRec.RequestShape),
		AttemptTrail: toAttemptRecordSlice(logRec.AttemptTrail),
		ScoreTrace:   toScoreTraceSlice(logRec.ScoreTrace),
	}, nil
}
