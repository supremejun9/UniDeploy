package service

import (
	"fmt"
	"github.com/unideploy/unideploy/internal/jenkins"
	"github.com/unideploy/unideploy/pkg/errx"
	"net/http"
	"testing"
)

func TestStageErrorsDoNotInvalidateSession(t *testing.T) {
	for _, upstream := range []error{jenkins.ErrUnauthorized, fmt.Errorf("wrapped: %w", jenkins.ErrUnauthorized), jenkins.ErrBuildNotFound, fmt.Errorf("offline")} {
		var result *errx.AppError
		if !errx.As(stageError(upstream), &result) || result.HTTPStatus == http.StatusUnauthorized || result.HTTPStatus == http.StatusForbidden {
			t.Fatalf("wrong upstream mapping: %+v", result)
		}
	}
}
