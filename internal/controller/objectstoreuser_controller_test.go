package controller

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"

	"github.com/IUCLabs/cephrgw-operator/api/v1alpha1"
	"github.com/IUCLabs/cephrgw-operator/internal/ceph"
)

type fakeRGW struct {
	deleteStatus int
	deleteCode   string
	userBuckets  string
	deletes      atomic.Int32
}

func (f *fakeRGW) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodDelete && r.URL.Path == "/admin/user":
		n := f.deletes.Add(1)
		w.WriteHeader(f.deleteStatus)
		_, _ = fmt.Fprintf(w, `{"Code":%q,"RequestId":"tx%021x-006b29e55a-edcee3-syd1","HostId":"edcee3-syd1-au"}`, f.deleteCode, n)
	case r.Method == http.MethodGet && r.URL.Path == "/admin/bucket" && r.URL.Query().Get("uid") != "":
		_, _ = w.Write([]byte(f.userBuckets))
	default:
		w.WriteHeader(http.StatusNotImplemented)
	}
}

func newTestOSUReconciler(t *testing.T, rgw *fakeRGW, objs ...client.Object) (*ObjectStoreUserReconciler, client.Client) {
	t.Helper()
	srv := httptest.NewServer(rgw)
	t.Cleanup(srv.Close)
	cc, err := ceph.NewClient(ceph.Config{Endpoint: srv.URL, AccessKey: "a", SecretKey: "s"})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme: %v", err)
	}
	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(objs...).
		WithStatusSubresource(&v1alpha1.ObjectStoreUser{}).
		Build()
	return &ObjectStoreUserReconciler{Client: c, Scheme: scheme, Ceph: cc}, c
}

func deletingOSU() *v1alpha1.ObjectStoreUser {
	now := metav1.NewTime(time.Now())
	return &v1alpha1.ObjectStoreUser{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "logs-archive-owner",
			Namespace:         "logging",
			Generation:        2,
			Finalizers:        []string{finalizer},
			DeletionTimestamp: &now,
		},
	}
}

func reconcileTwice(t *testing.T, r *ObjectStoreUserReconciler, c client.Client) (res [2]ctrl.Result, errs [2]error, rvs [2]string, last *v1alpha1.ObjectStoreUser) {
	t.Helper()
	key := types.NamespacedName{Namespace: "logging", Name: "logs-archive-owner"}
	for i := 0; i < 2; i++ {
		res[i], errs[i] = r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key})
		var got v1alpha1.ObjectStoreUser
		if err := c.Get(context.Background(), key, &got); err != nil {
			t.Fatalf("get after reconcile %d: %v", i, err)
		}
		rvs[i] = got.ResourceVersion
		last = &got
	}
	return
}

func TestOSUDeleteUserOwnsBucketsBacksOffWithStableStatus(t *testing.T) {
	rgw := &fakeRGW{deleteStatus: http.StatusConflict, deleteCode: "BucketAlreadyExists", userBuckets: `["logs-archive"]`}
	r, c := newTestOSUReconciler(t, rgw, deletingOSU())

	res, errs, rvs, got := reconcileTwice(t, r, c)

	for i := range res {
		if errs[i] != nil {
			t.Fatalf("reconcile %d returned error %v; want nil so it is not retried hot", i, errs[i])
		}
		if res[i].RequeueAfter != requeueSteady {
			t.Errorf("reconcile %d RequeueAfter=%v want %v", i, res[i].RequeueAfter, requeueSteady)
		}
	}
	if rgw.deletes.Load() != 2 {
		t.Fatalf("RGW delete calls=%d want 2", rgw.deletes.Load())
	}
	if rvs[0] != rvs[1] {
		t.Errorf("second identical failure rewrote status: resourceVersion %s -> %s", rvs[0], rvs[1])
	}
	cond := meta.FindStatusCondition(got.Status.Conditions, "Ready")
	if cond == nil || cond.Reason != "UserOwnsBuckets" {
		t.Fatalf("Ready condition=%+v want reason UserOwnsBuckets", cond)
	}
	if !strings.Contains(cond.Message, "logs-archive") || strings.Contains(cond.Message, "tx0") {
		t.Errorf("message %q should name the bucket and carry no tx id", cond.Message)
	}
	if len(got.Finalizers) != 1 {
		t.Errorf("finalizer must be kept while the user owns buckets, got %v", got.Finalizers)
	}
}

func TestOSUDeleteGenericFailureReturnsErrorWithStableStatus(t *testing.T) {
	rgw := &fakeRGW{deleteStatus: http.StatusInternalServerError, deleteCode: "InternalError", userBuckets: `[]`}
	r, c := newTestOSUReconciler(t, rgw, deletingOSU())

	res, errs, rvs, got := reconcileTwice(t, r, c)

	for i := range res {
		if errs[i] == nil {
			t.Fatalf("reconcile %d returned nil error; want error so the rate limiter backs off", i)
		}
		if res[i].RequeueAfter != 0 {
			t.Errorf("reconcile %d RequeueAfter=%v want 0", i, res[i].RequeueAfter)
		}
	}
	if rvs[0] != rvs[1] {
		t.Errorf("second identical failure rewrote status: resourceVersion %s -> %s", rvs[0], rvs[1])
	}
	cond := meta.FindStatusCondition(got.Status.Conditions, "Ready")
	if cond == nil || cond.Reason != "DeleteFailed" {
		t.Fatalf("Ready condition=%+v want reason DeleteFailed", cond)
	}
	if cond.Message != "InternalError edcee3-syd1-au" {
		t.Errorf("message=%q want tx id stripped", cond.Message)
	}
}

func TestOwnObjectPredicate(t *testing.T) {
	base := &v1alpha1.ObjectStoreUser{ObjectMeta: metav1.ObjectMeta{
		Name: "u", Namespace: "ns", Generation: 3, ResourceVersion: "10", Finalizers: []string{finalizer},
	}}
	now := metav1.NewTime(time.Now())
	cases := []struct {
		name   string
		mutate func(o *v1alpha1.ObjectStoreUser)
		want   bool
	}{
		{"status only", func(o *v1alpha1.ObjectStoreUser) {
			o.Status.Phase = "Error"
			o.Status.Conditions = []metav1.Condition{{Type: "Ready", Message: "BucketAlreadyExists tx2"}}
		}, false},
		{"spec change bumps generation", func(o *v1alpha1.ObjectStoreUser) { o.Generation = 4 }, true},
		{"deletion without generation bump", func(o *v1alpha1.ObjectStoreUser) { o.DeletionTimestamp = &now }, true},
		{"finalizer removed", func(o *v1alpha1.ObjectStoreUser) { o.Finalizers = nil }, true},
		{"annotation nudge", func(o *v1alpha1.ObjectStoreUser) { o.Annotations = map[string]string{"x": "y"} }, true},
	}
	p := ownObjectPredicate()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			next := base.DeepCopy()
			next.ResourceVersion = "11"
			tc.mutate(next)
			if got := p.Update(event.UpdateEvent{ObjectOld: base, ObjectNew: next}); got != tc.want {
				t.Errorf("Update=%v want %v", got, tc.want)
			}
		})
	}
	if !p.Create(event.CreateEvent{Object: base}) {
		t.Error("Create events must reconcile")
	}
}
