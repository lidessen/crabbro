package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/lidessen/crabbro/internal/configstage"
	"github.com/lidessen/crabbro/pkg/api"
)

// UpdatePlanMetadata atomically updates the optional non-secret description
// and billing metadata on an existing live gateway plan YAML file while
// preserving comments, key ordering, model format, transforms, and credential
// references. Nil fields leave the existing YAML value untouched; an empty
// Description or empty Billing removes that key.
func (s *Store) UpdatePlanMetadata(id string, req api.GatewayPlanMetadataRequest) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("invalid id %q", id)
	}
	if req.Billing != nil {
		if err := req.Billing.Validate(); err != nil {
			return err
		}
	}
	if req.Description != nil {
		if len(*req.Description) > 1024 {
			return fmt.Errorf("description exceeds 1024 characters")
		}
	}
	dir, err := s.dirForKind(KindPlan)
	if err != nil {
		return err
	}
	livePath := filepath.Join(dir, id+".yaml")
	fi, err := os.Lstat(livePath)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("plan %q not found: %w", id, os.ErrNotExist)
		}
		return fmt.Errorf("read plan %q: %w", id, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("plan %q is a symlink", id)
	}
	if req.Description == nil && req.Billing == nil {
		return nil
	}
	data, err := os.ReadFile(livePath)
	if err != nil {
		return fmt.Errorf("read plan %q: %w", id, err)
	}
	updated, err := patchPlanMetadataYAML(data, req)
	if err != nil {
		return err
	}
	if int64(len(updated)) > MaxFileBytes {
		return fmt.Errorf("file exceeds 256 KiB")
	}
	if diags := s.validateBytes(KindPlan, id, id+".yaml", updated); len(diags) > 0 {
		return fmt.Errorf("%s: %s", diags[0].Path, diags[0].Message)
	}
	if err := configstage.WriteDraft(dir, id, updated); err != nil {
		return err
	}
	if err := s.Commit(KindPlan, id); err != nil {
		_ = configstage.DiscardDraft(dir, id)
		return err
	}
	return nil
}

func patchPlanMetadataYAML(data []byte, req api.GatewayPlanMetadataRequest) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("invalid YAML: %w", err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("plan YAML must be a mapping document")
	}
	root := doc.Content[0]

	if req.Description != nil {
		desc := strings.TrimSpace(*req.Description)
		if desc == "" {
			deleteMappingKey(root, "description")
		} else {
			setMappingNode(root, "description", &yaml.Node{
				Kind:  yaml.ScalarNode,
				Tag:   "!!str",
				Value: desc,
			}, "id")
		}
	}

	if req.Billing != nil {
		billing := req.Billing.Normalized()
		if billing == nil {
			deleteMappingKey(root, "billing")
		} else {
			node := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			if billing.Kind != "" {
				appendStringPair(node, "kind", billing.Kind)
			}
			if billing.Cycle != "" {
				appendStringPair(node, "cycle", billing.Cycle)
			}
			if billing.Allowance != "" {
				appendStringPair(node, "allowance", billing.Allowance)
			}
			if billing.ExpiresAt != "" {
				appendStringPair(node, "expiresAt", billing.ExpiresAt)
			}
			anchor := "description"
			if findMappingKey(root, anchor) < 0 {
				anchor = "id"
			}
			setMappingNode(root, "billing", node, anchor)
		}
	}

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, fmt.Errorf("encode YAML: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("encode YAML: %w", err)
	}
	return buf.Bytes(), nil
}

func findMappingKey(m *yaml.Node, key string) int {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Kind == yaml.ScalarNode && m.Content[i].Value == key {
			return i
		}
	}
	return -1
}

func deleteMappingKey(m *yaml.Node, key string) {
	idx := findMappingKey(m, key)
	if idx < 0 {
		return
	}
	m.Content = append(m.Content[:idx], m.Content[idx+2:]...)
}

func setMappingNode(m *yaml.Node, key string, val *yaml.Node, afterKey string) {
	if idx := findMappingKey(m, key); idx >= 0 {
		val.HeadComment = m.Content[idx+1].HeadComment
		val.LineComment = m.Content[idx+1].LineComment
		m.Content[idx+1] = val
		return
	}
	kNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
	if afterIdx := findMappingKey(m, afterKey); afterIdx >= 0 {
		insertAt := afterIdx + 2
		tail := append([]*yaml.Node{kNode, val}, m.Content[insertAt:]...)
		m.Content = append(m.Content[:insertAt], tail...)
		return
	}
	m.Content = append(m.Content, kNode, val)
}

func appendStringPair(m *yaml.Node, key, val string) {
	m.Content = append(m.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: val},
	)
}
