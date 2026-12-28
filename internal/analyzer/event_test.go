package analyzer

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestEventAnalyzerSkipsEventsForGonePods(t *testing.T) {
	warn := func(name, pod string) *corev1.Event {
		return &corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Namespace: "shop", Name: name},
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "shop", Name: pod},
			Type:           corev1.EventTypeWarning, Reason: "BackOff",
		}
	}
	live := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web-1"}}
	c := fake.NewSimpleClientset(live, warn("e1", "web-1"), warn("e2", "deleted-pod"))
	f, err := EventAnalyzer{}.Analyze(context.Background(), c, Scope{Namespace: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	if len(f) != 1 || f[0].Resource.Name != "web-1" {
		t.Errorf("want only the live pod's event, got %+v", f)
	}
}
