package max

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestAXOperatorBinding(t *testing.T) {
	for _, field := range []string{"", "task", "taskUID", "actorUID", "actor", "atespace"} {
		data := map[string]string{"task": "alwayson", "taskUID": "task-1", "actor": "alwayson", "actorUID": "actor-1", "atespace": "default"}
		if field != "" {
			data[field] = "invalid!"
		}
		client := fake.NewSimpleClientset(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "identity", Namespace: "alwayson"}, Data: data})
		a := AXIdentity{Bindings: client.CoreV1().ConfigMaps("alwayson"), BindingName: "identity"}
		got, err := a.discover(context.Background(), testBase, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(launch))}, nil
		}), nil)
		if field == "" && (got != owner || err != nil) {
			t.Fatalf("%v %v", got, err)
		}
		if field != "" && err != ErrOwner {
			t.Fatalf("accepted invalid %s", field)
		}
	}
}
