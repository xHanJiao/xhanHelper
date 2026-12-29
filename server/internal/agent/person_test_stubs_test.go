package agent

import (
	"context"

	"xhan-helper/internal/model"
)

type emptyPersonCoreLoader struct{}

func (emptyPersonCoreLoader) ListCoreActive(_ context.Context, _ string, _ int) ([]model.Person, error) {
	return nil, nil
}

type emptyPersonActiveLoader struct{}

func (emptyPersonActiveLoader) ListActivePersonIDs(_ context.Context, _ string) ([]string, error) {
	return nil, nil
}

type nopSummaryRecomputer struct{}

func (nopSummaryRecomputer) RecomputeAfterPurge(_ context.Context, _ string, _ []string) {}
