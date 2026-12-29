package controller

import "context"

type noopSummaryRecomputer struct{}

func (noopSummaryRecomputer) RecomputeAfterPurge(_ context.Context, _ string, _ []string) {}
