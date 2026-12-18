package providers

import (
	"context"
	"encoding/hex"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/zaawi/llm-router/ai-control/internal/db"
)

// A stable environment reference keeps credentials out of aliases and ConfigMaps.
func Reference(id, label string) string {
	if label == "" {
		return Env[id]
	}
	return Env[id] + "_PROFILE_" + hex.EncodeToString([]byte(label))
}

type Profile struct {
	Label       string     `json:"label"`
	Default     bool       `json:"is_default"`
	Fingerprint string     `json:"masked_fingerprint"`
	Verified    *time.Time `json:"last_verified_at"`
}

var labelPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9 _.()-]{0,39}$`)

func ValidLabel(label string) bool {
	return labelPattern.MatchString(label) && strings.TrimSpace(label) == label && db.Clean(label) == label
}

func (c Client) Default(id string) string { return string(c.Keys[Env[id]+"_DEFAULT"]) }
func (c Client) Use(id, label string) (Client, bool) {
	if Env[id] == "" || !ValidLabel(label) || len(c.Keys[Reference(id, label)]) == 0 {
		return Client{}, false
	}
	c.Profile = label
	return c, true
}
func (c Client) Profiles(ctx context.Context, id string) ([]Profile, error) {
	list := []Profile{}
	prefix := Env[id] + "_PROFILE_"
	for name := range c.Keys {
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		raw, err := hex.DecodeString(strings.TrimPrefix(name, prefix))
		if err != nil {
			continue
		}
		label := string(raw)
		p, ok := c.Use(id, label)
		if !ok {
			continue
		}
		st, err := p.Status(ctx, id, false)
		if err != nil {
			return nil, err
		}
		list = append(list, Profile{label, label == c.Default(id), st.Fingerprint, st.Verified})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Label < list[j].Label })
	return list, nil
}

type Change struct{ Action, Label, Key string }

func (c Client) Change(id string, in Change, models []db.Model) error {
	invalid := errors.New("invalid profile or key")
	if Env[id] == "" || !ValidLabel(in.Label) {
		return invalid
	}
	ref := Reference(id, in.Label)
	exists := len(c.Keys[ref]) > 0
	current := c.Default(id)
	switch in.Action {
	case "add", "rotate":
		if exists != (in.Action == "rotate") || len(in.Key) > 4096 || in.Key == "" || strings.ContainsAny(in.Key, " \r\n\t\x00") || in.Label == in.Key {
			return invalid
		}
		c.Keys[ref] = []byte(in.Key)
		if current == "" {
			current = in.Label
		}
	case "default":
		if !exists {
			return invalid
		}
		current = in.Label
	case "delete":
		if !exists {
			return invalid
		}
		if current == in.Label {
			return errors.New("Select another default before deleting this profile")
		}
		for _, m := range models {
			if m.Provider == id && m.Profile == in.Label {
				return errors.New("Profile is referenced by an alias")
			}
		}
		delete(c.Keys, ref)
	default:
		return invalid
	}
	c.Keys[Env[id]+"_DEFAULT"] = []byte(current)
	c.Keys[Env[id]] = c.Keys[Reference(id, current)]
	return nil
}
