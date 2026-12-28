package main

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/lidessen/crabbro/internal/gatewayview"
	"github.com/lidessen/crabbro/pkg/api"
	"github.com/lidessen/crabbro/pkg/client"
)

type Bridge struct {
	ctx                context.Context
	client             *client.Client
	udsPath            string
	launchCapture      func(targetURL, proxyURL string) (CaptureBrowserResult, error)
	secretPlansTimeout time.Duration
	authMu             sync.Mutex
	authCancels        map[string]context.CancelFunc
}
type SnapshotPayload struct {
	RulesAvailable bool                      `json:"rulesAvailable"`
	UDSPath        string                    `json:"udsPath"`
	Connected      bool                      `json:"connected"`
	Error          string                    `json:"error,omitempty"`
	Status         api.DaemonStatus          `json:"status"`
	Requests       []api.RequestSummary      `json:"requests"`
	Offloads       []gatewayview.OffloadRule `json:"offloads"`
	Rules          []api.Rule                `json:"rules"`
}

func (b *Bridge) Snapshot() (SnapshotPayload, error) {
	p := SnapshotPayload{UDSPath: b.udsPath}
	var err error
	if p.Status, err = b.client.Status(b.ctx); err != nil {
		p.Error = err.Error()
		return p, nil
	}
	p.Connected = true
	requests, err := b.client.ListRequests(b.ctx, client.RequestQuery{Limit: 100})
	if err != nil {
		p.Error += fmt.Sprintf(" requests: %v", err)
	}
	p.Requests = requests.Requests
	if p.Rules, err = b.client.ListRules(b.ctx); err != nil {
		p.Error += fmt.Sprintf(" rules: %v", err)
	} else {
		p.RulesAvailable = true
		p.Offloads = gatewayview.DescribeOffloadRules(p.Rules)
	}
	return p, nil
}
func (b *Bridge) GetRequest(id string) (api.RequestDetailResponse, error) {
	return b.client.GetRequest(b.ctx, id, client.Include{Headers: true, Body: true})
}
func (b *Bridge) SetRuleEnabled(id string, enabled bool) (api.Rule, error) {
	if enabled {
		return b.client.EnableRule(b.ctx, id)
	}
	return b.client.DisableRule(b.ctx, id)
}
func (b *Bridge) ReplayRequest(id string) (api.VerifyResult, error) {
	return b.client.Replay(b.ctx, api.VerifyRequest{RequestID: id})
}
