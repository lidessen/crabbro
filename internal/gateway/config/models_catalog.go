package config

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/shared"
)

// ModelsCatalogFile is the optional declarative model metadata override file
// located relative to the gateway config root (e.g. ~/.crabbro/gateway/models.yaml).
const ModelsCatalogFile = "models.yaml"

// ModelCatalog holds optional declarative model overrides loaded from models.yaml.
// Defaults apply across all providers; Providers apply only to matching plan.Provider
// values and take precedence over Defaults.
type ModelCatalog struct {
	Defaults  map[string]*rawModelSpec
	Providers map[string]map[string]*rawModelSpec
}

type rawModelCatalog struct {
	Version   int                                  `yaml:"version"`
	Defaults  map[string]*rawModelSpec             `yaml:"defaults,omitempty"`
	Providers map[string]map[string]*rawModelSpec  `yaml:"providers,omitempty"`
}

// canonicalModelFamily strips any leading provider/vendor prefix segments and
// lowercases the model name so vendor-prefixed IDs inherit canonical defaults
// (e.g. "deepseek/deepseek-v4.1-flash" -> "deepseek-v4.1-flash").
func canonicalModelFamily(modelID string) string {
	s := strings.TrimSpace(modelID)
	if idx := strings.LastIndexByte(s, '/'); idx >= 0 {
		s = strings.TrimSpace(s[idx+1:])
	}
	return strings.ToLower(s)
}

func lookupCaseInsensitiveExact(defaults map[string]*rawModelSpec, modelID string) *rawModelSpec {
	target := strings.ToLower(strings.TrimSpace(modelID))
	if target == "" {
		return nil
	}
	var match *rawModelSpec
	found := false
	for key, spec := range defaults {
		if strings.ToLower(strings.TrimSpace(key)) != target {
			continue
		}
		if found {
			// Ambiguous case-variant keys: refuse to pick arbitrarily.
			return nil
		}
		match = spec
		found = true
	}
	return match
}

func lookupCanonicalFamily(defaults map[string]*rawModelSpec, canonical string) *rawModelSpec {
	var match *rawModelSpec
	found := false
	for key, spec := range defaults {
		if strings.ContainsRune(key, '/') {
			continue
		}
		if strings.ToLower(strings.TrimSpace(key)) != canonical {
			continue
		}
		if found {
			// Ambiguous case-variant canonical keys: refuse to pick arbitrarily.
			return nil
		}
		match = spec
		found = true
	}
	return match
}

func (c *ModelCatalog) lookup(providerID, modelID string) (defFamily, defExact, prov *rawModelSpec) {
	if c == nil {
		return nil, nil, nil
	}
	if len(c.Defaults) > 0 {
		defExact = c.Defaults[modelID]
		if defExact == nil {
			defExact = lookupCaseInsensitiveExact(c.Defaults, modelID)
		}
		if canon := canonicalModelFamily(modelID); canon != "" {
			if fam := lookupCanonicalFamily(c.Defaults, canon); fam != nil && fam != defExact {
				defFamily = fam
			}
		}
	}
	if providerID != "" && c.Providers != nil {
		if models := c.Providers[providerID]; models != nil {
			prov = models[modelID]
		}
	}
	return defFamily, defExact, prov
}

// LoadModelCatalog reads and validates models.yaml inside rootDir.
// When the file does not exist, it returns (nil, nil, true).
func LoadModelCatalog(rootDir string) (*ModelCatalog, []shared.Diagnostic, bool) {
	if strings.TrimSpace(rootDir) == "" {
		return nil, nil, true
	}
	path := filepath.Join(rootDir, ModelsCatalogFile)
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, true
		}
		return nil, []shared.Diagnostic{{File: ModelsCatalogFile, Path: "$", Message: "unreadable"}}, false
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, []shared.Diagnostic{{File: ModelsCatalogFile, Path: "$", Message: "symlink"}}, false
	}
	if fi.IsDir() {
		return nil, []shared.Diagnostic{{File: ModelsCatalogFile, Path: "$", Message: "models.yaml must be a regular file"}}, false
	}
	if fi.Size() > MaxFileBytes {
		return nil, []shared.Diagnostic{{File: ModelsCatalogFile, Path: "$", Message: "file exceeds 256 KiB"}}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, []shared.Diagnostic{{File: ModelsCatalogFile, Path: "$", Message: "unreadable"}}, false
	}
	cat, diags := ParseModelCatalogBytes(ModelsCatalogFile, data)
	if len(diags) > 0 {
		return nil, diags, false
	}
	return cat, nil, true
}

// ParseModelCatalogBytes strictly decodes and validates a models.yaml document.
func ParseModelCatalogBytes(filename string, data []byte) (*ModelCatalog, []shared.Diagnostic) {
	if int64(len(data)) > MaxFileBytes {
		return nil, []shared.Diagnostic{{File: filename, Path: "$", Message: "file exceeds 256 KiB"}}
	}
	var raw rawModelCatalog
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&raw); err != nil {
		if err == io.EOF {
			return nil, []shared.Diagnostic{{File: filename, Path: "$", Message: "empty YAML document"}}
		}
		return nil, []shared.Diagnostic{{File: filename, Path: "$", Message: fmt.Sprintf("invalid YAML: %v", err)}}
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, []shared.Diagnostic{{File: filename, Path: "$", Message: "models.yaml must contain a single YAML document"}}
	}

	var diags []shared.Diagnostic
	if raw.Version != 1 {
		diags = append(diags, shared.Diagnostic{
			File:    filename,
			Path:    "$.version",
			Message: fmt.Sprintf("unsupported models.yaml version %d (expected 1)", raw.Version),
		})
	}

	for _, modelID := range sortedKeys(raw.Defaults) {
		path := "$.defaults." + modelID
		if strings.TrimSpace(modelID) == "" {
			diags = append(diags, shared.Diagnostic{File: filename, Path: "$.defaults", Message: "model id cannot be empty"})
			continue
		}
		validateRawModelSpec(filename, path, raw.Defaults[modelID], &diags)
	}
	for _, providerID := range sortedKeys(raw.Providers) {
		pPath := "$.providers." + providerID
		if strings.TrimSpace(providerID) == "" {
			diags = append(diags, shared.Diagnostic{File: filename, Path: "$.providers", Message: "provider id cannot be empty"})
			continue
		}
		models := raw.Providers[providerID]
		for _, modelID := range sortedKeys(models) {
			mPath := pPath + "." + modelID
			if strings.TrimSpace(modelID) == "" {
				diags = append(diags, shared.Diagnostic{File: filename, Path: pPath, Message: "model id cannot be empty"})
				continue
			}
			validateRawModelSpec(filename, mPath, models[modelID], &diags)
		}
	}

	if len(diags) > 0 {
		return nil, diags
	}
	return &ModelCatalog{
		Defaults:  raw.Defaults,
		Providers: raw.Providers,
	}, nil
}

func validateRawModelSpec(filename, basePath string, spec *rawModelSpec, diags *[]shared.Diagnostic) {
	if spec == nil {
		return
	}
	if spec.Endpoints != nil {
		for i, ep := range *spec.Endpoints {
			if protocol.ProtocolFamily(ep) == "" {
				*diags = append(*diags, shared.Diagnostic{
					File:    filename,
					Path:    fmt.Sprintf("%s.endpoints[%d]", basePath, i),
					Message: fmt.Sprintf("unknown endpoint protocol %q", ep),
				})
			}
		}
	}
	if spec.ModelFamily != "" && !ValidModelFamily(spec.ModelFamily) {
		*diags = append(*diags, shared.Diagnostic{
			File:    filename,
			Path:    basePath + ".modelFamily",
			Message: fmt.Sprintf("invalid modelFamily %q (expected lowercase canonical token)", spec.ModelFamily),
		})
	}
	if spec.Tier != "" && spec.Tier != TierFast && spec.Tier != TierStrong && spec.Tier != TierFrontier {
		*diags = append(*diags, shared.Diagnostic{
			File:    filename,
			Path:    basePath + ".tier",
			Message: fmt.Sprintf("invalid tier %q (expected fast, strong, or frontier)", spec.Tier),
		})
	}
	if spec.CodingScore != nil && (math.IsNaN(*spec.CodingScore) || math.IsInf(*spec.CodingScore, 0) || *spec.CodingScore < 0 || *spec.CodingScore > 1) {
		*diags = append(*diags, shared.Diagnostic{
			File:    filename,
			Path:    basePath + ".codingScore",
			Message: "codingScore must be between 0 and 1",
		})
	}
	if spec.ContextWindow < 0 || (spec.ContextWindow > 0 && spec.ContextWindow < 1024) {
		*diags = append(*diags, shared.Diagnostic{
			File:    filename,
			Path:    basePath + ".contextWindow",
			Message: "contextWindow must be 0 or >= 1024",
		})
	}
	if spec.MaxOutputTokens < 0 {
		*diags = append(*diags, shared.Diagnostic{
			File:    filename,
			Path:    basePath + ".maxOutputTokens",
			Message: "maxOutputTokens must be >= 0",
		})
	}
	if spec.CacheTTL != "" {
		if d, err := ParseDuration(spec.CacheTTL); err != nil || d <= 0 {
			*diags = append(*diags, shared.Diagnostic{
				File:    filename,
				Path:    basePath + ".cacheTtl",
				Message: "invalid cacheTtl duration",
			})
		}
	}
	if spec.RequestTransform != nil {
		reqT := mergeRequestTransform(defaultTransformSpec(), spec.RequestTransform)
		if err := reqT.Validate(""); err != nil {
			*diags = append(*diags, shared.Diagnostic{
				File:    filename,
				Path:    basePath + ".requestTransform",
				Message: err.Error(),
			})
		}
	}
	if spec.ResponseTransform != nil {
		respT := mergeResponseTransform(defaultResponseTransformSpec(), spec.ResponseTransform)
		if err := respT.Validate(""); err != nil {
			*diags = append(*diags, shared.Diagnostic{
				File:    filename,
				Path:    basePath + ".responseTransform",
				Message: err.Error(),
			})
		}
	}
}
