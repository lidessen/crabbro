package main

import (
	"context"
	"fmt"
	"github.com/lidessen/crabbro/pkg/api"
	"github.com/lidessen/crabbro/pkg/client"
)

type Bridge struct {
	ctx     context.Context
	client  *client.Client
	udsPath string
}
type SnapshotPayload struct {
	UDSPath   string                    `json:"udsPath"`
	Connected bool                      `json:"connected"`
	Error     string                    `json:"error,omitempty"`
	Status    api.DaemonStatus          `json:"status"`
	Gateway   api.GatewayStatusResponse `json:"gateway"`
	Plans     []api.GatewayPlanStatus   `json:"plans"`
	Routes    []api.GatewayRouteStatus  `json:"routes"`
	Requests  []api.RequestSummary      `json:"requests"`
	Rules     []api.Rule                `json:"rules"`
}

func (b *Bridge) Snapshot() (SnapshotPayload, error) {
	p := SnapshotPayload{UDSPath: b.udsPath}
	var err error
	if p.Status, err = b.client.Status(b.ctx); err != nil {
		p.Error = err.Error()
		return p, nil
	}
	p.Connected = true
	if p.Gateway, err = b.client.GatewayStatus(b.ctx); err != nil {
		p.Error = fmt.Sprintf("gateway status: %v", err)
	}
	if p.Plans, err = b.client.ListGatewayPlans(b.ctx); err != nil {
		p.Error += fmt.Sprintf(" plans: %v", err)
	}
	if p.Routes, err = b.client.ListGatewayRoutes(b.ctx); err != nil {
		p.Error += fmt.Sprintf(" routes: %v", err)
	}
	requests, err := b.client.ListRequests(b.ctx, client.RequestQuery{Limit: 100})
	if err != nil {
		p.Error += fmt.Sprintf(" requests: %v", err)
	}
	p.Requests = requests.Requests
	if p.Rules, err = b.client.ListRules(b.ctx); err != nil {
		p.Error += fmt.Sprintf(" rules: %v", err)
	}
	return p, nil
}
func (b *Bridge) GetRequest(id string) (any, error) {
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
