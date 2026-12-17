package setup

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// SessionValues are the "session:" keys init writes. Other keys of the
// section (max_duration, idle_suspend, ...) are left as they are.
type SessionValues struct {
	Region            string
	Profile           string // written only when set
	Image             string // image ARN
	ImageVersion      string
	ExecutionRole     string // role ARN
	NetworkConnectors []string
}

// UpdateSession writes v into the "session:" section of the YAML file at
// path, keeping every other key, section and comment. The previous file is
// copied to path+".bak" first.
func UpdateSession(path string, v SessionValues) (bool, error) {
	return rewrite(path, func(data []byte) ([]byte, bool, error) {
		return setSessionYAML(data, v)
	})
}

// ForgetSession removes the "session:" keys that point at resources destroy
// deleted: image and image_version for the image, execution_role for the
// role, the connector from network_connectors. A key is removed only when its
// value is the deleted ARN. It reports whether the file changed (then the
// previous file is in path+".bak").
func ForgetSession(path string, d DestroyResult) (bool, error) {
	return rewrite(path, func(data []byte) ([]byte, bool, error) {
		return forgetSessionYAML(data, d)
	})
}

// rewrite applies edit to the file at path. When edit reports a change, the
// old file is copied to path+".bak" and the new one replaces it atomically
// with the same permissions.
func rewrite(path string, edit func([]byte) ([]byte, bool, error)) (bool, error) {
	orig, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	out, changed, err := edit(orig)
	if err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	if !changed {
		return false, nil
	}
	if err := os.WriteFile(path+".bak", orig, info.Mode().Perm()); err != nil {
		return false, fmt.Errorf("backup: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".sluice-*.yaml")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	if _, err := tmp.Write(out); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	return true, os.Rename(tmp.Name(), path)
}

func forgetSessionYAML(data []byte, d DestroyResult) ([]byte, bool, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, false, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, false, nil
	}
	sess := mapValue(doc.Content[0], "session")
	if sess == nil || sess.Kind != yaml.MappingNode {
		return nil, false, nil
	}
	changed := false
	if d.ImageArn != "" && scalarIs(mapValue(sess, "image"), d.ImageArn) {
		changed = deleteKey(sess, "image") || changed
		changed = deleteKey(sess, "image_version") || changed
	}
	if d.ExecutionRoleArn != "" && scalarIs(mapValue(sess, "execution_role"), d.ExecutionRoleArn) {
		changed = deleteKey(sess, "execution_role") || changed
	}
	if seq := mapValue(sess, "network_connectors"); d.ConnectorArn != "" && seq != nil && seq.Kind == yaml.SequenceNode {
		kept := seq.Content[:0]
		for _, n := range seq.Content {
			if n.Kind == yaml.ScalarNode && n.Value == d.ConnectorArn {
				changed = true
				continue
			}
			kept = append(kept, n)
		}
		seq.Content = kept
		if len(kept) == 0 {
			deleteKey(sess, "network_connectors")
		}
	}
	if !changed {
		return nil, false, nil
	}
	out, err := encodeYAML(&doc)
	return out, err == nil, err
}

func scalarIs(n *yaml.Node, v string) bool {
	return n != nil && n.Kind == yaml.ScalarNode && n.Value == v
}

// deleteKey removes key and its value from mapping m.
func deleteKey(m *yaml.Node, key string) bool {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content = append(m.Content[:i], m.Content[i+2:]...)
			return true
		}
	}
	return false
}

func encodeYAML(doc *yaml.Node) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// setSessionYAML returns data with the session values set.
func setSessionYAML(data []byte, v SessionValues) ([]byte, bool, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, false, err
	}
	if doc.Kind == 0 { // empty file
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, false, errors.New("top level is not a mapping")
	}
	root := doc.Content[0]

	sess := mapValue(root, "session")
	if sess == nil {
		sess = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		root.Content = append(root.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "session"}, sess)
	} else if sess.Kind != yaml.MappingNode {
		return nil, false, errors.New(`"session" is not a mapping`)
	}

	changed := false
	set := func(c bool) { changed = changed || c }
	set(setScalar(sess, "region", v.Region, 0))
	if v.Profile != "" {
		set(setScalar(sess, "profile", v.Profile, 0))
	}
	set(setScalar(sess, "image", v.Image, 0))
	// Quoted, or YAML reads "14.0" as a number.
	set(setScalar(sess, "image_version", v.ImageVersion, yaml.DoubleQuotedStyle))
	set(setScalar(sess, "execution_role", v.ExecutionRole, 0))
	set(setSequence(sess, "network_connectors", v.NetworkConnectors))
	if !changed {
		// Same values: leave the file (and its formatting) alone.
		return nil, false, nil
	}
	out, err := encodeYAML(&doc)
	return out, err == nil, err
}

// mapValue returns the value node of key in mapping m, or nil.
func mapValue(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// setScalar sets key to a string value, keeping the comments of an existing
// value node. It reports whether the value changed.
func setScalar(m *yaml.Node, key, value string, style yaml.Style) bool {
	if n := mapValue(m, key); n != nil {
		if n.Kind == yaml.ScalarNode && n.Value == value {
			return false
		}
		n.Kind, n.Tag, n.Value, n.Style, n.Content = yaml.ScalarNode, "!!str", value, style, nil
		return true
	}
	m.Content = append(m.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value, Style: style})
	return true
}

// setSequence sets key to a list of strings. It reports whether the list
// changed.
func setSequence(m *yaml.Node, key string, values []string) bool {
	if n := mapValue(m, key); n != nil && n.Kind == yaml.SequenceNode && len(n.Content) == len(values) {
		same := true
		for i, c := range n.Content {
			if c.Kind != yaml.ScalarNode || c.Value != values[i] {
				same = false
				break
			}
		}
		if same {
			return false
		}
	}
	items := make([]*yaml.Node, 0, len(values))
	for _, v := range values {
		items = append(items, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v})
	}
	if n := mapValue(m, key); n != nil {
		n.Kind, n.Tag, n.Value, n.Style, n.Content = yaml.SequenceNode, "!!seq", "", 0, items
		return true
	}
	m.Content = append(m.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		&yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: items})
	return true
}
