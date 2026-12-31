package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/siwc"
	"go.yaml.in/yaml/v4"
)

var gatewayAuthIsTerminal = func(input io.Reader) bool { return tuiIsTerminal(input) }

var gatewayPlanID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

func gatewayAuthProvision(ctx context.Context, cfg *clientConfig, target, planID string, method provider.AuthKind, fromStdin bool, input io.Reader, out io.Writer, login func(siwc.Store, gatewaySIWCStatusEntry) error) (err error) {
	var prompt *tuiPrompt
	if !fromStdin && nonInteractiveReason(false) == "" {
		prompt = newTUIPrompt(ctx, input, tuiPromptWriter(out))
	}
	if prompt != nil {
		rail := &tuiRailWriter{out: prompt.out, sym: prompt.symbols()}
		if err := rail.header("Crabbro Gateway Auth"); err != nil {
			return err
		}
		defer func() {
			if err == nil {
				return
			}
			status := tuiStatusFailed
			message := "Gateway authentication failed."
			if errors.Is(err, errTUICanceled) || errors.Is(err, errTUIInterrupted) || ctx.Err() != nil {
				status = tuiStatusCanceled
				message = "Gateway authentication canceled or timed out."
			}
			_ = rail.footer(status, message)
		}()
	}

	_, reg := resolveCLIProviders(cfg)
	if target == "" {
		if fromStdin || !gatewayAuthIsTerminal(input) || nonInteractiveReason(false) != "" {
			return usageErrorf("usage.missing_argument", "%s", gatewayAuthLoginFullUsage)
		}
		target, err = selectGatewayAuthProviderFromRegistry(reg, method, input, out, prompt)
		if err != nil {
			return err
		}
	}
	if !gatewayPlanID.MatchString(target) || (planID != "" && !gatewayPlanID.MatchString(planID)) {
		return usageErrorf("usage.invalid_value", "invalid gateway plan or provider ID")
	}
	loginExisting := func(refs gatewaySIWCStatusEntry) error {
		if err := login(gatewayAuthStore(), refs); err != nil {
			return err
		}
		if prompt != nil {
			return nil
		}
		if _, err := fmt.Fprintln(out, gatewayAuthSessionSaved); err != nil {
			return errors.New("print gateway authentication status failed")
		}
		return nil
	}
	loginLocal := func(plan *config.Plan, method provider.AuthKind) error {
		if err := loginGatewayExisting(plan, method, fromStdin, input, out, prompt, loginExisting); err != nil {
			return err
		}
		if prompt != nil {
			_, placeholder := plan.Models["replace-with-model-id"]
			return gatewayAuthSummary(prompt.out, plan.ID, plan.Provider, gatewayPlanLoginMethod(plan), gatewayAuthPlanPath(plan.ID), placeholder)
		}
		return nil
	}

	p, isProvider := reg.Lookup(target)
	explicitPlan := planID != ""
	if !explicitPlan {
		if isProvider {
			method, err = selectGatewayAuthMethod(p, method, fromStdin, input, out, prompt)
			if err != nil {
				return err
			}
			planID, err = nextAvailableGatewayPlanID(p.ID, method, gatewayAuthStore().Secrets.Dir)
			if err != nil {
				return err
			}
		} else {
			local, found, err := readGatewayAuthPlanWithRegistry(target, reg)
			if err != nil {
				return err
			}
			if found {
				return loginLocal(local, method)
			}
			refs, remoteErr := gatewayAuthPlan(cfg, target)
			if remoteErr != nil {
				return remoteErr
			}
			if method != "" && method != provider.OAuthSIWC {
				return errors.New("existing plan uses oauth authentication")
			}
			if fromStdin {
				return usageErrorf("usage.invalid_arguments", "--stdin requires api-key authentication")
			}
			if err := loginExisting(refs); err != nil {
				return err
			}
			if prompt != nil {
				return gatewayAuthSummary(prompt.out, refs.PlanID, "openai", provider.OAuthSIWC, "Managed by gateway daemon", false)
			}
			return nil
		}
	} else if !isProvider {
		return errors.New("provider not found")
	}

	if !gatewayPlanID.MatchString(planID) {
		return usageErrorf("usage.invalid_value", "invalid gateway plan ID")
	}
	existing, _, err := readGatewayAuthPlanWithRegistry(planID, reg)
	if err != nil {
		return err
	}
	if existing != nil {
		existingMethod := gatewayPlanLoginMethod(existing)
		if existing.Provider != p.ID || (method != "" && existingMethod != method) {
			return fmt.Errorf("gateway plan %q already exists with different provider or authentication", planID)
		}
		if method == "" {
			method = existingMethod
		}
	}
	if explicitPlan {
		method, err = selectGatewayAuthMethod(p, method, fromStdin, input, out, prompt)
		if err != nil {
			return err
		}
	}
	if existing != nil {
		return loginLocal(existing, method)
	}
	if (p.DefaultBaseURL == "" || len(p.DefaultEndpoints) == 0) && len(p.Endpoints) == 0 {
		return errors.New("provider has no default endpoint; configure a plan manually")
	}
	refs := gatewaySIWCStatusEntry{PlanID: planID, SessionRef: planID + "_siwc_session", HostIDRef: planID + "_siwc_host"}
	keyRef := planID + "_api_key"
	if secret.ValidRef(keyRef) != nil || secret.ValidRef(refs.SessionRef) != nil || secret.ValidRef(refs.HostIDRef) != nil {
		return errors.New("plan ID is too long for generated secret references")
	}
	endpoints := map[string]any{}
	if len(p.DefaultEndpoints) > 0 && p.DefaultBaseURL != "" {
		for _, ep := range p.DefaultEndpoints {
			if method != provider.OAuthSIWC || ep == config.ProtocolOpenAIResponses {
				endpoints[ep] = map[string]string{"baseUrl": p.DefaultBaseURL}
			}
		}
	} else {
		for proto, ep := range p.Endpoints {
			if method != provider.OAuthSIWC || proto == config.ProtocolOpenAIResponses {
				endpoints[proto] = map[string]string{"baseUrl": ep.BaseURL}
			}
		}
	}
	modelSupportsEndpoints := func(model string) bool {
		def, ok := p.Models[model]
		if !ok || len(def.Endpoints) == 0 {
			return true
		}
		for _, ep := range def.Endpoints {
			if _, ok := endpoints[ep]; ok {
				return true
			}
		}
		return false
	}
	models := map[string]any{}
	for _, model := range p.DefaultModels {
		if modelSupportsEndpoints(model) {
			models[model] = map[string]any{}
		}
	}
	if len(models) == 0 {
		for model := range p.Models {
			if modelSupportsEndpoints(model) {
				models[model] = map[string]any{}
			}
		}
	}
	placeholder := len(models) == 0
	if placeholder {
		models["replace-with-model-id"] = map[string]any{}
	}
	plan := map[string]any{"version": 1, "id": planID, "provider": p.ID, "endpoints": endpoints, "models": models}
	if method == provider.APIKey {
		plan["credential"] = keyRef
	} else {
		plan["siwc"] = config.SIWCSpec{SessionRef: refs.SessionRef, HostIDRef: refs.HostIDRef}
	}
	body, err := yaml.Marshal(plan)
	if err != nil {
		return errors.New("prepare gateway plan failed")
	}
	if _, diags := config.ValidatePlanBytesWithRegistry(planID+".yaml", planID, body, reg); len(diags) != 0 {
		return errors.New("provider defaults cannot form a valid gateway plan")
	}
	newRefs := []string{keyRef}
	if method == provider.OAuthSIWC {
		newRefs = []string{refs.SessionRef, refs.HostIDRef}
	}
	secretDir := gatewayAuthStore().Secrets.Dir
	for _, ref := range newRefs {
		_, err := os.Lstat(filepath.Join(secretDir, ref))
		if err == nil {
			return errors.New("generated secret reference already exists; choose a different --plan")
		}
		if !errors.Is(err, os.ErrNotExist) {
			return errors.New("check gateway secret reference failed")
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(secretDir, 0700); err != nil {
		return errors.New("create gateway secret directory failed")
	}
	if err := os.Chmod(secretDir, 0700); err != nil {
		return errors.New("protect gateway secret directory failed")
	}
	// Keep new credentials private until authentication succeeds. Staging here
	// allows publication with hard links that cannot replace existing secrets.
	pendingDir, err := os.MkdirTemp(secretDir, ".gateway-auth-*")
	if err != nil {
		return errors.New("stage gateway authentication secrets failed")
	}
	defer func() {
		if cleanupErr := os.RemoveAll(pendingDir); cleanupErr != nil {
			err = errors.Join(err, errors.New("remove staged gateway authentication secrets failed"))
		}
	}()
	pending := siwc.Store{Secrets: secret.New(pendingDir)}
	if method == provider.APIKey {
		if err := saveGatewayAPIKey(pending.Secrets, keyRef, fromStdin, input, prompt); err != nil {
			return err
		}
	} else if err := login(pending, refs); err != nil {
		return err
	}
	if err := createGatewayAuthPlan(ctx, planID, body, pendingDir, secretDir, newRefs); err != nil {
		return err
	}
	if prompt != nil {
		return gatewayAuthSummary(prompt.out, planID, p.ID, method, gatewayAuthPlanPath(planID), placeholder)
	}
	if method == provider.OAuthSIWC {
		fmt.Fprintln(out, gatewayAuthSessionSaved)
	}
	fmt.Fprintln(out, "Gateway plan created.")
	if placeholder {
		fmt.Fprintln(out, "Replace the placeholder model in the plan with a model ID before use.")
	}
	return nil
}

func gatewayAuthPlanMatches(plan *config.Plan, providerID string, method provider.AuthKind) bool {
	return plan.Provider == providerID && gatewayPlanLoginMethod(plan) == method
}

func gatewayPlanLoginMethod(plan *config.Plan) provider.AuthKind {
	if plan.SIWC != nil {
		return provider.OAuthSIWC
	}
	return provider.APIKey
}

func gatewayLoginMethods(p provider.ProviderSpec) []provider.AuthKind {
	if p.ID == "openai" {
		return []provider.AuthKind{provider.APIKey, provider.OAuthSIWC}
	}
	if len(p.PluginAuthMethods) == 0 || slices.ContainsFunc(p.PluginAuthMethods, func(auth provider.AuthMethodSpec) bool {
		return auth.Kind == provider.APIKey
	}) {
		return []provider.AuthKind{provider.APIKey}
	}
	return nil
}

func selectGatewayAuthProvider(method provider.AuthKind, input io.Reader, out io.Writer, inline *tuiPrompt) (string, error) {
	return selectGatewayAuthProviderFromRegistry(provider.DefaultRegistry, method, input, out, inline)
}

func selectGatewayAuthProviderFromRegistry(reg *provider.Registry, method provider.AuthKind, input io.Reader, out io.Writer, inline *tuiPrompt) (string, error) {
	if reg == nil {
		reg = provider.DefaultRegistry
	}
	var choices []provider.ProviderSpec
	for _, p := range reg.List() {
		methods := gatewayLoginMethods(p)
		hasEndpoint := (p.DefaultBaseURL != "" && len(p.DefaultEndpoints) > 0) || len(p.Endpoints) > 0
		if hasEndpoint && len(methods) > 0 &&
			(method == "" || slices.Contains(methods, method)) {
			choices = append(choices, p)
		}
	}
	if len(choices) == 0 {
		if method != "" {
			return "", fmt.Errorf("no providers available for gateway auth login with --method %s", method)
		}
		return "", errors.New("no providers available for gateway auth login")
	}

	if inline != nil {
		options := make([]tuiOption, 0, len(choices))
		for _, p := range choices {
			var methods []string
			for _, method := range gatewayLoginMethods(p) {
				methods = append(methods, string(method))
			}
			options = append(options, tuiOption{
				value: p.ID,
				label: fmt.Sprintf("%s (%s)", p.DisplayName, p.ID),
				hint:  strings.Join(methods, ", "),
			})
		}
		return inline.selectOption("Select a provider", "Provider", options)
	}

	var prompt strings.Builder
	fmt.Fprintln(&prompt, "Select a provider:")
	for i, p := range choices {
		methods := gatewayLoginMethods(p)
		names := make([]string, len(methods))
		for j, method := range methods {
			names[j] = string(method)
		}
		fmt.Fprintf(&prompt, "  %d. %s (%s) [%s]\n", i+1, p.DisplayName, p.ID, strings.Join(names, ", "))
	}
	fmt.Fprint(&prompt, "Choice [number or provider ID]: ")
	if _, err := io.WriteString(out, prompt.String()); err != nil {
		return "", err
	}

	// Read only this line so the authentication method prompt can read the next one.
	var line [128]byte
	for i := range line {
		_, err := io.ReadFull(input, line[i:i+1])
		if err == io.EOF || (err == nil && line[i] == '\n') {
			choice := strings.TrimSpace(string(line[:i]))
			if number, err := strconv.Atoi(choice); err == nil && number >= 1 && number <= len(choices) {
				return choices[number-1].ID, nil
			}
			for _, p := range choices {
				if choice == p.ID {
					return p.ID, nil
				}
			}
			break
		}
		if err != nil {
			return "", errors.New("read provider choice failed")
		}
	}
	return "", errors.New("invalid provider choice; enter a listed number or provider ID")
}

func gatewayAuthDerivedPlanID(providerID string, method provider.AuthKind) string {
	return providerID + "-" + string(method)
}

func nextAvailableGatewayPlanID(providerID string, method provider.AuthKind, secretDir string) (string, error) {
	base := providerID
	if method == provider.OAuthSIWC {
		base = gatewayAuthDerivedPlanID(providerID, method)
	}
	for i := 1; i <= 999; i++ {
		candidate := base
		if i > 1 {
			candidate = fmt.Sprintf("%s-%d", base, i)
		}
		if _, err := os.Lstat(gatewayAuthPlanPath(candidate)); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", errors.New("check existing gateway plan failed")
		}
		refs := []string{candidate + "_api_key"}
		if method == provider.OAuthSIWC {
			refs = []string{candidate + "_siwc_session", candidate + "_siwc_host"}
		}
		occupied := false
		for _, ref := range refs {
			if _, err := os.Lstat(filepath.Join(secretDir, ref)); err == nil {
				occupied = true
				break
			} else if !errors.Is(err, os.ErrNotExist) {
				return "", errors.New("check gateway secret reference failed")
			}
		}
		if !occupied {
			return candidate, nil
		}
	}
	return "", errors.New("too many plans for this provider; specify a custom --plan")
}

func validateGatewayAuthMethod(method provider.AuthKind) error {
	if method == provider.OAuthSIWC || method == provider.APIKey {
		return nil
	}
	return usageErrorf("usage.invalid_value", "invalid --method %q; valid options are %s, %s", method, provider.OAuthSIWC, provider.APIKey)
}

func selectGatewayAuthMethod(p provider.ProviderSpec, method provider.AuthKind, fromStdin bool, input io.Reader, out io.Writer, prompt *tuiPrompt) (provider.AuthKind, error) {
	choices := gatewayLoginMethods(p)
	if method != "" {
		if err := validateGatewayAuthMethod(method); err != nil {
			return "", err
		}
		if !slices.Contains(choices, method) {
			return "", usageErrorf("usage.invalid_value", "no matching login method is supported by provider")
		}
		choices = []provider.AuthKind{method}
	}
	if len(choices) == 0 {
		return "", usageErrorf("usage.invalid_value", "no matching login method is supported by provider")
	}
	if fromStdin {
		for _, choice := range choices {
			if choice == provider.APIKey {
				return choice, nil
			}
		}
		return "", usageErrorf("usage.invalid_arguments", "--stdin requires api-key authentication")
	}
	if len(choices) == 1 {
		return choices[0], nil
	}
	if prompt != nil {
		method, err := prompt.selectOption("Select an authentication method", "Authentication", []tuiOption{
			{value: string(provider.OAuthSIWC), label: "OAuth (Sign in with ChatGPT)", hint: "Use your ChatGPT / Codex subscription"},
			{value: string(provider.APIKey), label: "API Key", hint: "Direct API key"},
		})
		return provider.AuthKind(method), err
	}

	if !gatewayAuthIsTerminal(input) || nonInteractiveReason(false) != "" {
		return "", usageErrorf("usage.missing_argument", "choose an authentication method with --method: oauth, api-key")
	}
	if _, err := fmt.Fprint(out, "Select an authentication method:\n  1) OAuth (Sign in with ChatGPT)\n  2) API Key (api-key)\nChoice [1/2]: "); err != nil {
		return "", err
	}
	choice, err := readGatewayAuthLine(input, 128)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", errors.New("read authentication method failed")
	}
	switch strings.TrimSpace(string(choice)) {
	case "1", "oauth":
		return provider.OAuthSIWC, nil
	case "2", "api-key":
		return provider.APIKey, nil
	default:
		return "", errors.New("invalid authentication method choice")
	}
}

func readGatewayAuthPlan(id string) (*config.Plan, bool, error) {
	return readGatewayAuthPlanWithRegistry(id, offlineCLIProviderRegistry(true))
}

func readGatewayAuthPlanWithRegistry(id string, reg *provider.Registry) (*config.Plan, bool, error) {
	path := gatewayAuthPlanPath(id)
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil || !fi.Mode().IsRegular() {
		return nil, false, errors.New("cannot safely read gateway plan")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false, errors.New("cannot read gateway plan")
	}
	p, diags := config.ValidatePlanBytesWithRegistry(id+".yaml", id, b, reg)
	if len(diags) != 0 {
		return nil, false, errors.New("existing gateway plan is invalid")
	}
	return p, true, nil
}

func loginGatewayExisting(p *config.Plan, method provider.AuthKind, fromStdin bool, input io.Reader, out io.Writer, prompt *tuiPrompt, login func(gatewaySIWCStatusEntry) error) error {
	existingMethod := gatewayPlanLoginMethod(p)
	if method != "" && method != existingMethod {
		return errors.New("authentication method does not match existing plan")
	}
	switch existingMethod {
	case provider.OAuthSIWC:
		if fromStdin {
			return usageErrorf("usage.invalid_arguments", "--stdin requires api-key authentication")
		}
		return login(gatewaySIWCStatusEntry{PlanID: p.ID, SessionRef: p.SIWC.SessionRef, HostIDRef: p.SIWC.HostIDRef})
	case provider.APIKey:
		if err := saveGatewayAPIKey(gatewayAuthStore().Secrets, p.Credential, fromStdin, input, prompt); err != nil {
			return err
		}
		if prompt != nil {
			return nil
		}
		_, err := fmt.Fprintln(out, "Gateway API key saved.")
		return err
	default:
		return errors.New("existing plan authentication method cannot be used with login")
	}
}

func saveGatewayAPIKey(store *secret.Store, ref string, fromStdin bool, input io.Reader, prompt *tuiPrompt) error {
	var key string
	var err error
	if prompt != nil {
		key, err = prompt.password()
	} else {
		key, err = readGatewayAPIKey(fromStdin, input)
	}
	if err != nil {
		return err
	}
	if err := store.Set(ref, key); err != nil {
		return errors.New("save gateway API key failed")
	}
	return nil
}

func readGatewayAPIKey(fromStdin bool, input io.Reader) (string, error) {
	if fromStdin {
		data, err := readGatewayAuthLine(input, 65536)
		if err != nil {
			return "", errors.New("read API key failed")
		}
		key := strings.TrimSpace(string(data))
		if key == "" {
			return "", errors.New("invalid API key input")
		}
		return key, nil
	}
	if !tuiIsTerminal(input) {
		return "", &cliError{
			Code:     "confirmation_required",
			Message:  "API key input requires a terminal or --stdin",
			Hint:     "Re-run with --stdin and pipe the key via stdin (for example: printf '%s' \"$API_KEY\" | crabbro gateway auth login <provider> --method api-key --stdin).",
			Details:  map[string]any{"reason": "stdin is redirected"},
			ExitCode: 2,
		}
	}
	if reason := nonInteractiveReason(false); reason != "" {
		return "", &cliError{
			Code:     "confirmation_required",
			Message:  "API key input requires an interactive terminal or --stdin",
			Hint:     "Re-run with --stdin and pipe the key via stdin (for example: printf '%s' \"$API_KEY\" | crabbro gateway auth login <provider> --method api-key --stdin).",
			Details:  map[string]any{"reason": reason},
			ExitCode: 2,
		}
	}
	prompt := tuiPromptFactory(rootCtx, input, os.Stderr)
	if prompt == nil {
		return "", &cliError{
			Code:     "confirmation_required",
			Message:  "interactive password input is unavailable",
			Hint:     "Re-run with --stdin and pipe the key via stdin.",
			ExitCode: 2,
		}
	}
	key, err := prompt.password()
	if err != nil {
		return "", err
	}
	if key == "" {
		return "", errors.New("invalid API key input")
	}
	return key, nil
}

// Read one bounded line without consuming input intended for the next prompt.
func readGatewayAuthLine(input io.Reader, limit int) ([]byte, error) {
	var data []byte
	var b [1]byte
	for len(data) <= limit {
		_, err := io.ReadFull(input, b[:])
		if errors.Is(err, io.EOF) || (err == nil && b[0] == '\n') {
			return data, nil
		}
		if err != nil {
			return nil, err
		}
		data = append(data, b[0])
	}
	return nil, errors.New("input line is too long")
}

func gatewayAuthPlanPath(id string) string {
	return filepath.Join(expandPath("~/.crabbro"), "gateway", "plans", id+".yaml")
}

func gatewayAuthSummary(out io.Writer, id, providerID string, method provider.AuthKind, path string, placeholder bool) error {
	rail := newTUIRailWriter(out)
	if placeholder {
		if err := rail.line("Replace the placeholder model in the plan with a model ID before use."); err != nil {
			return err
		}
	}
	for _, line := range []string{
		fmt.Sprintf("Plan: %s", id),
		fmt.Sprintf("Provider: %s", providerID),
		fmt.Sprintf("Authentication: %s", method),
		fmt.Sprintf("Plan file: %s", path),
	} {
		if err := rail.line(line); err != nil {
			return err
		}
	}
	return rail.footer(tuiStatusSuccess, "Gateway authentication saved.")
}

func createGatewayAuthPlan(ctx context.Context, id string, body []byte, pendingDir, secretDir string, refs []string) (err error) {
	dir := filepath.Join(expandPath("~/.crabbro"), "gateway", "plans")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return errors.New("create gateway plan directory failed")
	}
	f, err := os.CreateTemp(dir, ".plan-*")
	if err != nil {
		return errors.New("create gateway plan failed")
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(body); err != nil {
		f.Close()
		return errors.New("write gateway plan failed")
	}
	if err = f.Close(); err != nil {
		return errors.New("write gateway plan failed")
	}
	// Publish secrets before the plan so readers never see a plan whose
	// credentials are still staged. Roll back only links made by this attempt.
	published := 0
	defer func() {
		if err == nil {
			return
		}
		for _, ref := range refs[:published] {
			if rollbackErr := removePublishedGatewaySecret(filepath.Join(pendingDir, ref), filepath.Join(secretDir, ref)); rollbackErr != nil {
				err = errors.Join(err, rollbackErr)
			}
		}
	}()
	for _, ref := range refs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.Link(filepath.Join(pendingDir, ref), filepath.Join(secretDir, ref)); err != nil {
			if errors.Is(err, os.ErrExist) {
				return errors.New("generated secret reference already exists; choose a different --plan")
			}
			return errors.New("publish gateway authentication secret failed")
		}
		published++
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err = os.Link(f.Name(), filepath.Join(dir, id+".yaml")); err != nil {
		return errors.New("gateway plan already exists or could not be created")
	}
	return nil
}

func removePublishedGatewaySecret(stagedPath, publishedPath string) error {
	staged, stagedErr := os.Lstat(stagedPath)
	published, err := os.Lstat(publishedPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if stagedErr != nil || err != nil {
		return errors.New("check published gateway authentication secret failed")
	}
	if os.SameFile(staged, published) {
		if err := os.Remove(publishedPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return errors.New("remove published gateway authentication secret failed")
		}
	}
	return nil
}
