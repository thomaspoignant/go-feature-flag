package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const plainFlag = `new-checkout:
  variations:
    old: false
    new: true
  defaultRule:
    variation: old
`

const promMetrics = `        - name: errors
          type: errors
          total: shop_requests_total{service="gateway",route="/checkout"}
          bad: shop_request_failures_total{service="gateway",route="/checkout"}
        - name: latency
          type: latency
          histogram: shop_request_duration_seconds_bucket{service="gateway",route="/checkout"}
        - name: conversion
          type: conversion
          total: shop_requests_total{service="gateway",route="/checkout"}
          converted: shop_purchases_total{service="gateway",route="/checkout"}
          delay: 1s
`

const traceMetrics = `        - name: errors
          type: errors
          traces: {service: gateway}
        - name: latency
          type: latency
          traces: {service: gateway}
        - name: conversion
          type: conversion
          traces: {service: gateway, converted: purchase}
          delay: 1s
`

// guardedFlag is what a person writes to release the new variation with a guard.
func guardedFlag(s Setup) string {
	metrics := promMetrics
	if s.Traces {
		metrics = traceMetrics
	}
	blind := ""
	if s.BlindAfter > 0 {
		blind = fmt.Sprintf("      blindAfter: %s\n", s.BlindAfter)
	}
	return plainFlag + fmt.Sprintf(`    guardedRollout:
      from: old
      to: new
      steps: [%s]
      stepDuration: %s
      baseline: %s
%s      metrics:
%s`, s.Steps, s.Step, s.Baseline, blind, metrics)
}

// clockFlag is the release of today: the percentage only depends on the time.
func clockFlag(start, end time.Time) string {
	return strings.Replace(plainFlag, "    variation: old\n", fmt.Sprintf(`    progressiveRollout:
      initial:
        variation: old
        percentage: 0
        date: %s
      end:
        variation: new
        percentage: 100
        date: %s
`, start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339)), 1)
}

// writeFlags replaces the file like a person or a deployment does.
func (s *Stack) writeFlags(content string) error {
	tmp := s.flagFile + ".new"
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.flagFile)
}

// snapshot is a content of the flag file.
type snapshot struct {
	At         time.Time `json:"at"`
	Status     string    `json:"status"`
	Step       int       `json:"step"`
	Percentage float64   `json:"percentage"`
	Reason     string    `json:"reason,omitempty"`

	content []byte
	valid   bool
}

func (s snapshot) final() bool { return s.Status == statusRolledBack || s.Status == statusCompleted }

const (
	statusRamping    = "ramping"
	statusRolledBack = "rolledBack"
	statusCompleted  = "completed"
)

func parseSnapshot(content []byte, at time.Time) snapshot {
	out := snapshot{At: at, content: content}
	var file map[string]struct {
		DefaultRule struct {
			GuardedRollout struct {
				State struct {
					Status     string  `yaml:"status"`
					Step       int     `yaml:"step"`
					Percentage float64 `yaml:"percentage"`
					Reason     string  `yaml:"reason"`
				} `yaml:"state"`
			} `yaml:"guardedRollout"`
		} `yaml:"defaultRule"`
	}
	if yaml.Unmarshal(content, &file) != nil {
		return out
	}
	f, ok := file[flagKey]
	if !ok {
		return out
	}
	out.valid = true
	state := f.DefaultRule.GuardedRollout.State
	out.Status, out.Step, out.Percentage, out.Reason = state.Status, state.Step, state.Percentage, state.Reason
	return out
}
