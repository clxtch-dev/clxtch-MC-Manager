// Copyright (c) 2026 clxtch.dev
package control

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
)

func (s *Control) presentation(w http.ResponseWriter, r *http.Request) {
	var input struct {
		MOTD         string
		IconUploadID *string
	}
	if !readJSON(w, r, &input) {
		return
	}
	if input.MOTD == "" || len(input.MOTD) > 512 || strings.ContainsAny(input.MOTD, "\x00\r\n") ||
		input.IconUploadID != nil && !uuid.MatchString(*input.IconUploadID) {
		problem(w, r, 422, "VALIDATION_FAILED", "Provide a single-line MOTD and an optional staged icon.")
		return
	}
	s.accept(w, r, "presentation", "", struct {
		MOTD     string
		UploadID *string
	}{input.MOTD, input.IconUploadID})
}
func (s *Control) presentationPlan(ctx context.Context, v model.Server, j model.Job) ([]byte, error) {
	var input struct {
		MOTD     string
		UploadID *string
	}
	if json.Unmarshal(j.Arguments, &input) != nil || input.MOTD == "" {
		return nil, errors.New("invalid presentation settings")
	}
	icon := ""
	if input.UploadID != nil {
		_, data, e := s.uploaded(ctx, v, j, installRequest{UploadID: *input.UploadID})
		if e != nil {
			return nil, e
		}
		icon = data
	}
	return mustJSON(map[string]any{"motd": input.MOTD, "icon": icon}), nil
}
