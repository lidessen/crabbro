package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/api"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/opencodeprovider"
	"github.com/lidessen/crabbro/internal/secret"
	wire "github.com/lidessen/crabbro/pkg/api"
	"go.yaml.in/yaml/v4"
)

var validPlanIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

type openCodeServiceAdapter struct {
	mgr         *opencodeprovider.Manager
	secrets     *secret.Store
	gatewayRoot string
	providers   *provider.Registry
	reload      func()
}

var _ api.OpenCodeService = (*openCodeServiceAdapter)(nil)

func newOpenCodeServiceAdapter(
	mgr *opencodeprovider.Manager,
	secrets *secret.Store,
	gatewayRoot string,
	providers *provider.Registry,
	reload func(),
) *openCodeServiceAdapter {
	return &openCodeServiceAdapter{
		mgr:         mgr,
		secrets:     secrets,
		gatewayRoot: gatewayRoot,
		providers:   providers,
		reload:      reload,
	}
}

func (a *openCodeServiceAdapter) List() []wire.OpenCodeProviderJSON {
	if a == nil || a.mgr == nil {
		return []wire.OpenCodeProviderJSON{}
	}
	records := a.mgr.List()
	out := make([]wire.OpenCodeProviderJSON, 0, len(records))
	for _, rec := range records {
		out = append(out, mapOpenCodeProvider(rec))
	}
	return out
}

func (a *openCodeServiceAdapter) Get(id string) (wire.OpenCodeProviderJSON, bool) {
	if a == nil || a.mgr == nil {
		return wire.OpenCodeProviderJSON{}, false
	}
	rec, ok := a.mgr.Get(id)
	if !ok {
		rec, ok = a.mgr.FindByProvider(id)
	}
	if !ok {
		return wire.OpenCodeProviderJSON{}, false
	}
	return mapOpenCodeProvider(rec), true
}

func (a *openCodeServiceAdapter) Install(ctx context.Context, req wire.OpenCodeInstallRequest) (wire.OpenCodeProviderJSON, error) {
	if a == nil || a.mgr == nil {
		return wire.OpenCodeProviderJSON{}, api.ErrOpenCodeUnavailable
	}
	if !req.Trust {
		return wire.OpenCodeProviderJSON{}, api.ErrOpenCodeTrustRequired
	}
	rec, err := a.mgr.Install(ctx, opencodeprovider.InstallRequest{
		Source:  req.Source,
		Trust:   req.Trust,
		Options: req.Options,
		Enabled: req.Enable,
	})
	if err != nil {
		return wire.OpenCodeProviderJSON{}, mapOpenCodeError(err)
	}
	return mapOpenCodeProvider(rec), nil
}

func (a *openCodeServiceAdapter) SetEnabled(id string, enabled bool) error {
	if a == nil || a.mgr == nil {
		return api.ErrOpenCodeUnavailable
	}
	return mapOpenCodeError(a.mgr.SetEnabled(id, enabled))
}

func (a *openCodeServiceAdapter) Uninstall(id string) error {
	if a == nil || a.mgr == nil {
		return api.ErrOpenCodeUnavailable
	}
	return mapOpenCodeError(a.mgr.Uninstall(id))
}

func (a *openCodeServiceAdapter) StartLogin(ctx context.Context, idOrProvider string, req wire.OpenCodeAuthStartRequest) (wire.OpenCodeAuthStartResponse, error) {
	if a == nil || a.mgr == nil {
		return wire.OpenCodeAuthStartResponse{}, api.ErrOpenCodeUnavailable
	}
	res, err := a.mgr.StartLogin(ctx, idOrProvider, req.MethodIndex)
	if err != nil {
		return wire.OpenCodeAuthStartResponse{}, mapOpenCodeError(err)
	}
	return wire.OpenCodeAuthStartResponse{
		SessionID:    res.SessionID,
		ProviderID:   res.ProviderID,
		PlanID:       strings.TrimSpace(req.PlanID),
		URL:          res.URL,
		Instructions: res.Instructions,
		Method:       res.Method,
	}, nil
}

func (a *openCodeServiceAdapter) resolveProviderRecord(idOrProvider string) (opencodeprovider.TrustedPackageRecord, bool) {
	if a == nil || a.mgr == nil {
		return opencodeprovider.TrustedPackageRecord{}, false
	}
	if rec, ok := a.mgr.Get(idOrProvider); ok {
		return rec, true
	}
	return a.mgr.FindByProvider(idOrProvider)
}

func (a *openCodeServiceAdapter) CompleteLogin(ctx context.Context, idOrProvider string, req wire.OpenCodeAuthCompleteRequest) (wire.OpenCodeAuthCompleteResponse, error) {
	if a == nil || a.mgr == nil {
		return wire.OpenCodeAuthCompleteResponse{}, api.ErrOpenCodeUnavailable
	}
	providerID := strings.TrimSpace(idOrProvider)
	rec, haveRec := a.resolveProviderRecord(idOrProvider)
	if haveRec {
		providerID = rec.ProviderID
	}
	planID := strings.TrimSpace(req.PlanID)
	if planID == "" {
		planID = sanitizePlanID(providerID)
	}
	if !validPlanIDPattern.MatchString(planID) {
		return wire.OpenCodeAuthCompleteResponse{}, &api.OpenCodePublicError{
			Status:  http.StatusBadRequest,
			Message: "invalid plan id: must match ^[a-z0-9][a-z0-9-]{0,63}$",
			Err:     api.ErrOpenCodeInvalidInput,
		}
	}
	res, err := a.mgr.CompleteLogin(ctx, req.SessionID, providerID, planID, req.Input)
	if err != nil {
		return wire.OpenCodeAuthCompleteResponse{}, mapOpenCodeError(err)
	}
	models := cleanUniqueModels(res.EligibleModels)
	if len(models) == 0 && haveRec {
		models = discoveredModelIDs(rec)
	}
	provisioned := false
	if a.gatewayRoot != "" && len(models) > 0 {
		if err := a.provisionPlan(providerID, planID, res.CredentialRef, models); err != nil {
			return wire.OpenCodeAuthCompleteResponse{}, &api.OpenCodePublicError{
				Status:  http.StatusInternalServerError,
				Message: "failed to provision gateway plan for authenticated account",
				Err:     err,
			}
		}
		provisioned = true
		if a.reload != nil {
			a.reload()
		}
	}
	expiresAt, _ := formatExpiresAt(res.Account.ExpiresAt)
	if models == nil {
		models = []string{}
	}
	return wire.OpenCodeAuthCompleteResponse{
		ProviderID:      providerID,
		PlanID:          planID,
		CredentialRef:   res.CredentialRef,
		AccountID:       res.Account.AccountID,
		ExpiresAt:       expiresAt,
		EligibleModels:  models,
		PlanProvisioned: provisioned,
	}, nil
}

func (a *openCodeServiceAdapter) CancelLogin(ctx context.Context, sessionID string) error {
	if a == nil || a.mgr == nil {
		return api.ErrOpenCodeUnavailable
	}
	return mapOpenCodeError(a.mgr.CancelLogin(ctx, sessionID))
}

func (a *openCodeServiceAdapter) Logout(ctx context.Context, idOrProvider string, planID string) error {
	if a == nil || a.mgr == nil {
		return api.ErrOpenCodeUnavailable
	}
	providerID := strings.TrimSpace(idOrProvider)
	if rec, ok := a.resolveProviderRecord(idOrProvider); ok {
		providerID = rec.ProviderID
	}
	planID = strings.TrimSpace(planID)
	if planID == "" {
		planID = sanitizePlanID(providerID)
	}
	if !validPlanIDPattern.MatchString(planID) {
		return api.ErrOpenCodeInvalidInput
	}
	credRef := ""
	planExists := false
	if p, ok := a.readPlanSummary(planID); ok {
		if p.Provider != providerID {
			return &api.OpenCodePublicError{
				Status:  http.StatusConflict,
				Message: "plan does not belong to this opencode provider",
				Err:     opencodeprovider.ErrConflict,
			}
		}
		planExists = true
		credRef = strings.TrimSpace(p.Credential)
	}
	if credRef == "" {
		credRef = opencodeprovider.SecretRefForPlan(providerID, planID)
	}
	if !strings.HasPrefix(credRef, "opencode-") {
		return &api.OpenCodePublicError{
			Status:  http.StatusBadRequest,
			Message: "refusing to delete non-opencode credential reference",
			Err:     api.ErrOpenCodeInvalidInput,
		}
	}
	if err := a.mgr.Logout(ctx, providerID, planID, credRef); err != nil {
		return mapOpenCodeError(err)
	}
	if planExists && a.reload != nil {
		a.reload()
	}
	return nil
}

func (a *openCodeServiceAdapter) EligibleModels(ctx context.Context, idOrProvider string, planID string, refresh bool) (wire.OpenCodeModelsResponse, error) {
	if a == nil || a.mgr == nil {
		return wire.OpenCodeModelsResponse{}, api.ErrOpenCodeUnavailable
	}
	rec, ok := a.resolveProviderRecord(idOrProvider)
	if !ok {
		return wire.OpenCodeModelsResponse{}, api.ErrOpenCodeNotFound
	}
	planID = strings.TrimSpace(planID)
	credRef := ""
	if planID != "" {
		if p, ok := a.readPlanSummary(planID); ok {
			if p.Provider == "" || p.Provider != rec.ProviderID {
				return wire.OpenCodeModelsResponse{}, &api.OpenCodePublicError{
					Status:  http.StatusConflict,
					Message: "plan does not belong to this opencode provider",
					Err:     opencodeprovider.ErrConflict,
				}
			}
			credRef = strings.TrimSpace(p.Credential)
		}
	}
	if !rec.HasModelFilter || planID == "" {
		return wire.OpenCodeModelsResponse{
			ProviderID: rec.ProviderID,
			PlanID:     planID,
			Models:     discoveredModelIDs(rec),
		}, nil
	}
	if credRef == "" {
		credRef = opencodeprovider.SecretRefForPlan(rec.ProviderID, planID)
	}
	models, err := a.mgr.EligibleModelsForAccount(ctx, rec.ID, planID, credRef, refresh)
	if err != nil {
		return wire.OpenCodeModelsResponse{}, mapOpenCodeError(err)
	}
	models = cleanUniqueModels(models)
	if models == nil {
		models = []string{}
	}
	return wire.OpenCodeModelsResponse{
		ProviderID: rec.ProviderID,
		PlanID:     planID,
		Models:     models,
	}, nil
}

func (a *openCodeServiceAdapter) ListAccounts(ctx context.Context) ([]wire.OpenCodeAccountStatusJSON, error) {
	if a == nil || a.mgr == nil {
		return []wire.OpenCodeAccountStatusJSON{}, nil
	}
	installedProviders := make(map[string]bool)
	for _, rec := range a.mgr.List() {
		if rec.ProviderID != "" {
			installedProviders[rec.ProviderID] = true
		}
	}
	if a.gatewayRoot == "" {
		return []wire.OpenCodeAccountStatusJSON{}, nil
	}
	plansDir := filepath.Join(a.gatewayRoot, "plans")
	entries, err := os.ReadDir(plansDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []wire.OpenCodeAccountStatusJSON{}, nil
		}
		return nil, err
	}
	var out []wire.OpenCodeAccountStatusJSON
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".yaml") {
			continue
		}
		planID := strings.TrimSuffix(name, ".yaml")
		p, ok := a.readPlanSummary(planID)
		if !ok {
			continue
		}
		if !installedProviders[p.Provider] {
			continue
		}
		credRef := strings.TrimSpace(p.Credential)
		if credRef == "" {
			credRef = opencodeprovider.SecretRefForPlan(p.Provider, p.ID)
		}
		st := a.mgr.AccountStatus(p.Provider, p.ID, credRef)
		expiresAt, expired := formatExpiresAt(st.Summary.ExpiresAt)
		models := p.Models
		if models == nil {
			models = []string{}
		}
		out = append(out, wire.OpenCodeAccountStatusJSON{
			PlanID:         p.ID,
			ProviderID:     p.Provider,
			CredentialRef:  st.CredentialRef,
			SignedIn:       st.Present,
			AccountID:      st.Summary.AccountID,
			ExpiresAt:      expiresAt,
			Expired:        expired,
			EligibleModels: models,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ProviderID != out[j].ProviderID {
			return out[i].ProviderID < out[j].ProviderID
		}
		return out[i].PlanID < out[j].PlanID
	})
	if out == nil {
		out = []wire.OpenCodeAccountStatusJSON{}
	}
	return out, nil
}

type planSummary struct {
	ID         string
	Provider   string
	Credential string
	Models     []string
}

func (a *openCodeServiceAdapter) readPlanSummary(planID string) (planSummary, bool) {
	if a == nil || a.gatewayRoot == "" || !validPlanIDPattern.MatchString(planID) {
		return planSummary{}, false
	}
	path := filepath.Join(a.gatewayRoot, "plans", planID+".yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		return planSummary{}, false
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil || doc == nil {
		return planSummary{}, false
	}
	ps := planSummary{ID: planID}
	if id, ok := doc["id"].(string); ok && strings.TrimSpace(id) != "" {
		ps.ID = strings.TrimSpace(id)
	}
	if prov, ok := doc["provider"].(string); ok {
		ps.Provider = strings.TrimSpace(prov)
	}
	if cred, ok := doc["credential"].(string); ok {
		ps.Credential = strings.TrimSpace(cred)
	}
	switch m := doc["models"].(type) {
	case []any:
		for _, item := range m {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				ps.Models = append(ps.Models, strings.TrimSpace(s))
			}
		}
	case map[string]any:
		for k := range m {
			if strings.TrimSpace(k) != "" {
				ps.Models = append(ps.Models, strings.TrimSpace(k))
			}
		}
	}
	sort.Strings(ps.Models)
	return ps, true
}

func (a *openCodeServiceAdapter) provisionPlan(providerID, planID, credRef string, models []string) error {
	if a.gatewayRoot == "" {
		return errors.New("gateway root directory is not configured")
	}
	plansDir := filepath.Join(a.gatewayRoot, "plans")
	if err := os.MkdirAll(plansDir, 0o700); err != nil {
		return err
	}
	var doc map[string]any
	planPath := filepath.Join(plansDir, planID+".yaml")
	if raw, err := os.ReadFile(planPath); err == nil {
		var existing map[string]any
		if yaml.Unmarshal(raw, &existing) == nil && existing != nil {
			doc = existing
		}
	}
	if doc == nil {
		doc = make(map[string]any)
	}
	doc["version"] = 1
	doc["id"] = planID
	doc["provider"] = providerID
	doc["credential"] = credRef
	delete(doc, "siwc")
	doc["models"] = models

	encoded, err := yaml.Marshal(doc)
	if err != nil {
		return err
	}
	store := config.OpenWithRegistry(a.gatewayRoot, a.providers)
	if err := store.Draft(config.KindPlan, planID, encoded); err != nil {
		return err
	}
	if diags := store.ValidateFile(config.KindPlan, planID); len(diags) > 0 {
		_ = store.Discard(config.KindPlan, planID)
		return fmt.Errorf("plan validation failed: %s", diags[0].Message)
	}
	if err := store.Commit(config.KindPlan, planID); err != nil {
		_ = store.Discard(config.KindPlan, planID)
		return err
	}
	return nil
}

func mapOpenCodeProvider(rec opencodeprovider.TrustedPackageRecord) wire.OpenCodeProviderJSON {
	models := make([]wire.OpenCodeModelSummaryJSON, 0, len(rec.Models))
	for _, dm := range rec.Models {
		models = append(models, wire.OpenCodeModelSummaryJSON{
			ID:              dm.ID,
			Name:            dm.Name,
			ContextWindow:   dm.ContextWindow,
			MaxOutputTokens: dm.MaxOutputTokens,
			Reasoning:       dm.Reasoning,
			ToolCall:        dm.ToolCall,
		})
	}
	authMethods := make([]wire.OpenCodeAuthMethodJSON, 0, len(rec.AuthMethods))
	for _, am := range rec.AuthMethods {
		authMethods = append(authMethods, wire.OpenCodeAuthMethodJSON{
			Index: am.Index,
			Type:  am.Type,
			Label: am.Label,
		})
	}
	installedAt := ""
	if !rec.InstalledAt.IsZero() {
		installedAt = rec.InstalledAt.UTC().Format(time.RFC3339)
	}
	trustedAt := ""
	if rec.Trusted && installedAt != "" {
		trustedAt = installedAt
	}
	return wire.OpenCodeProviderJSON{
		ID:             rec.ID,
		PackageName:    rec.Name,
		Version:        rec.Version,
		Source:         rec.Source,
		Trusted:        rec.Trusted,
		Enabled:        rec.Enabled,
		ProviderID:     rec.ProviderID,
		DisplayName:    rec.DisplayName,
		BaseURL:        rec.BaseURL,
		Models:         models,
		AuthMethods:    authMethods,
		HasUsage:       rec.HasUsage,
		HasModelFilter: rec.HasModelFilter,
		InstalledAt:    installedAt,
		TrustedAt:      trustedAt,
	}
}

func mapOpenCodeError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, opencodeprovider.ErrTrustRequired):
		return api.ErrOpenCodeTrustRequired
	case errors.Is(err, opencodeprovider.ErrSessionNotFound):
		return api.ErrOpenCodeSessionNotFound
	case errors.Is(err, opencodeprovider.ErrNotFound):
		return api.ErrOpenCodeNotFound
	case errors.Is(err, opencodeprovider.ErrInvalidInput):
		return api.ErrOpenCodeInvalidInput
	case errors.Is(err, opencodeprovider.ErrAuthFailed):
		return api.ErrOpenCodeAuthFailed
	case errors.Is(err, opencodeprovider.ErrConflict):
		return &api.OpenCodePublicError{
			Status:  http.StatusConflict,
			Message: "opencode credential conflict",
			Err:     err,
		}
	default:
		return err
	}
}

func formatExpiresAt(raw int64) (string, bool) {
	if raw <= 0 {
		return "", false
	}
	var t time.Time
	if raw > 1_000_000_000_000 {
		t = time.UnixMilli(raw).UTC()
	} else {
		t = time.Unix(raw, 0).UTC()
	}
	return t.Format(time.RFC3339), time.Now().After(t)
}

func sanitizePlanID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 64 {
		out = strings.TrimRight(out[:64], "-")
	}
	return out
}

func cleanUniqueModels(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	var out []string
	for _, m := range in {
		id := strings.TrimSpace(m)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	sort.Strings(out)
	if len(out) > 128 {
		out = out[:128]
	}
	return out
}

func discoveredModelIDs(rec opencodeprovider.TrustedPackageRecord) []string {
	ids := make([]string, 0, len(rec.Models))
	for _, dm := range rec.Models {
		if strings.TrimSpace(dm.ID) != "" {
			ids = append(ids, strings.TrimSpace(dm.ID))
		}
	}
	out := cleanUniqueModels(ids)
	if out == nil {
		return []string{}
	}
	return out
}
