package controller

import (
	"context"
	"errors"
	"time"

	"github.com/rs/zerolog"
	eventsv1 "k8s.io/api/events/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	eventinformers "k8s.io/client-go/informers/events/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
)

type Watch struct {
	factory informers.SharedInformerFactory
	events  eventinformers.TypedEventInformer
}

func NewWatch(client kubernetes.Interface, namespace string, resync time.Duration) *Watch {
	factory := informers.NewSharedInformerFactoryWithOptions(client, resync, informers.WithNamespace(namespace))
	return &Watch{factory: factory, events: factory.Events().V1().Events()}
}

// ListEvents returns read-only cache objects from the same namespace-scoped informer.
func (w *Watch) ListEvents() ([]*eventsv1.Event, error) {
	if !w.events.Informer().HasSynced() {
		return nil, errors.New("Event cache is syncing")
	}
	return w.events.Lister().List(labels.Everything())
}

func (w *Watch) Run(ctx context.Context, options LogOptions, log zerolog.Logger, onWarning func(*eventsv1.Event)) error {
	if options.Dedup && (options.Window <= 0 || options.MaxKeys <= 0) {
		return errors.New("dedup-window and dedup-max-keys must be positive with dedup enabled")
	}
	events := newEventLog(log, options)
	informer := w.events.TypedInformer()
	if err := informer.SetWatchErrorHandlerWithContext(func(_ context.Context, _ *cache.Reflector, err error) {
		log.Error().Err(err).Msg("Event list/watch failed")
	}); err != nil {
		return err
	}
	_, err := informer.AddTypedEventHandler(eventinformers.EventDetailedHandlerFuncs{
		AddFunc: func(event *eventsv1.Event, initial bool) {
			events.observe(event, "add", initial)
			if !initial && event.Type == "Warning" && onWarning != nil {
				onWarning(event)
			}
		},
		UpdateFunc: func(old, event *eventsv1.Event) {
			// A local resync delivers the same stored revision again.
			if options.Dedup && old.ResourceVersion == event.ResourceVersion {
				return
			}
			events.observe(event, "update", false)
			if event.Type == "Warning" && onWarning != nil && old.ResourceVersion != event.ResourceVersion {
				onWarning(event)
			}
		},
		DeleteFunc: func(deleted eventinformers.DeletedEvent) {
			level := zerolog.DebugLevel
			if event := deleted.OptionalObj; event != nil && event.Type == "Warning" {
				level = zerolog.WarnLevel
			}
			log.WithLevel(level).Str("operation", "delete").Str("event_key", deleted.GetKey()).Msg("Event removed from cache")
		},
	})
	if err != nil {
		return err
	}

	w.factory.StartWithContext(ctx)
	defer events.flush()
	defer w.factory.Shutdown()
	if !cache.WaitForCacheSync(ctx.Done(), informer.HasSynced) {
		return ctx.Err()
	}
	log.Info().Msg("Event cache synced")
	if !options.Dedup {
		<-ctx.Done()
		return ctx.Err()
	}
	ticker := time.NewTicker(min(options.Window, time.Second))
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case now := <-ticker.C:
			events.expire(now)
		}
	}
}

func EventCount(event *eventsv1.Event) int32 {
	count := int32(1)
	if event.Series != nil {
		count = event.Series.Count
	} else if event.DeprecatedCount > 0 {
		count = event.DeprecatedCount
	}
	return count
}

func eventFields(line *zerolog.Event, event *eventsv1.Event) *zerolog.Event {
	return line.Str("event_name", event.Name).Str("event_uid", string(event.UID)).
		Str("resource_version", event.ResourceVersion).Str("type", event.Type).
		Str("reporting_controller", event.ReportingController).
		Str("reason", event.Reason).Str("note", event.Note).Int32("count", EventCount(event)).
		Str("regarding_kind", event.Regarding.Kind).Str("regarding_namespace", event.Regarding.Namespace).
		Str("regarding_name", event.Regarding.Name)
}
