package max

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	typedcore "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/util/retry"
)

// ConfigMapStore uses only Get and Update on one pre-created, namespaced
// ConfigMap. Store scheduling metadata and opaque report references here,
// never credentials or report bodies. Completed IDs remain deduplication keys.
type ConfigMapStore struct {
	maps typedcore.ConfigMapInterface
	name string
}

var _ Store = (*ConfigMapStore)(nil)

func NewConfigMapStore(maps typedcore.ConfigMapInterface, name string) (*ConfigMapStore, error) {
	if maps == nil || strings.TrimSpace(name) == "" {
		return nil, errors.New("max: ConfigMap client and name required")
	}
	return &ConfigMapStore{maps: maps, name: name}, nil
}

// IDs can contain characters that Kubernetes disallows in ConfigMap keys.
// Check the embedded ID on reads so a misplaced record cannot be claimed.
const workPrefix = "max.v1."

func workKey(id string) string {
	return fmt.Sprintf("%s%x", workPrefix, sha256.Sum256([]byte(id)))
}

func decodeWork(key, value string) (Work, error) {
	var w Work
	if err := json.Unmarshal([]byte(value), &w); err != nil {
		return Work{}, fmt.Errorf("max: decode %s: %w", key, err)
	}
	if w.Version == 0 || workKey(w.ID) != key || !validWork(w) {
		return Work{}, fmt.Errorf("max: invalid record %s", key)
	}
	return w, nil
}

// Reject corrupted deadlines instead of treating absent timestamps as overdue.
func validWork(w Work) bool {
	if !utf8.ValidString(w.ID) || strings.TrimSpace(w.ID) == "" || w.RequestedAt.IsZero() || !w.DueAt.After(w.RequestedAt) ||
		w.Owner.Task == "" || w.Owner.Atespace == "" || w.Owner.TaskUID == "" || w.Owner.ActorUID == "" {
		return false
	}
	switch w.Phase {
	case Pending:
		return w.Attempts == 0
	case Running:
		return w.Attempts > 0 && !w.LastAttemptAt.Before(w.DueAt) && w.LeaseUntil.After(w.LastAttemptAt)
	case RetryPending:
		return w.Attempts > 0 && !w.LastAttemptAt.Before(w.DueAt) && w.RetryAt.After(w.LastAttemptAt)
	case Succeeded:
		return !w.CompletedAt.IsZero() && w.ReportRef != ""
	case Failed, Cancelled:
		return !w.CompletedAt.IsZero()
	default:
		return false
	}
}

func (s *ConfigMapStore) get(ctx context.Context) (*corev1.ConfigMap, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.maps.Get(ctx, s.name, metav1.GetOptions{})
}

func (s *ConfigMapStore) List(ctx context.Context) ([]Work, error) {
	cm, err := s.get(ctx)
	if err != nil {
		return nil, err
	}
	var out []Work
	for key, value := range cm.Data {
		if !strings.HasPrefix(key, workPrefix) {
			continue
		}
		w, err := decodeWork(key, value)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, nil
}

func (s *ConfigMapStore) Load(ctx context.Context, id string) (Work, error) {
	cm, err := s.get(ctx)
	if err != nil {
		return Work{}, err
	}
	key := workKey(id)
	raw, exists := cm.Data[key]
	if !exists {
		return Work{}, ErrNotFound
	}
	return decodeWork(key, raw)
}

// Save retries API-level conflicts against a fresh ConfigMap. An application
// conflict means the caller's decision is stale and must be reconciled again.
func (s *ConfigMapStore) Save(ctx context.Context, w Work) (Work, error) {
	key := workKey(w.ID)
	next := w
	next.Version++
	if next.Version == 0 || !validWork(next) {
		return Work{}, errors.New("max: invalid work")
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return Work{}, err
	}
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cm, err := s.get(ctx)
		if err != nil {
			return err
		}
		if cm.ResourceVersion == "" {
			return errors.New("max: refusing unversioned ConfigMap update")
		}
		if value, exists := cm.Data[key]; exists {
			old, err := decodeWork(key, value)
			if err != nil {
				return err
			}
			if old.Version != w.Version || old.ID != w.ID || old.Owner != w.Owner ||
				!old.RequestedAt.Equal(w.RequestedAt) || !old.DueAt.Equal(w.DueAt) {
				return ErrConflict
			}
		} else if w.Version != 0 {
			return ErrConflict
		}
		if cm.Data == nil {
			cm.Data = make(map[string]string)
		}
		cm.Data[key] = string(raw)
		_, err = s.maps.Update(ctx, cm, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		return Work{}, err
	}
	return next, nil
}
