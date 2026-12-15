package runtime_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/code/runner/dockerproxy"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	rt "github.com/tyk-swe/olp/internal/code/runner/runtime"
	v1 "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

func TestDockerDriver(t *testing.T) {
	t.Parallel()
	id := strings.Repeat("a", 64)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer proxy" {
			t.Error("missing proxy authorization")
		}
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /healthz":
			w.WriteHeader(200)
		case "POST /v1/containers/stage", "POST /v1/containers/runner":
			var in dockerproxy.CreateRequest
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Error(err)
				return
			}
			e := in.Env
			if strings.HasSuffix(r.URL.Path, "stage") {
				if e["OLP_STAGE_JOB_ID"] != "job" || e["OLP_STAGE_TOKEN"] != "stage" || e["OLP_STAGE_PI"] != "true" || e["OLP_STAGE_SOURCE"] != "npm:example" {
					t.Error("invalid stage settings")
				}
			} else if e["OLP_RUNNER_TOKEN"] != "runner" || e["OLP_PROVIDER"] != "p" || e["OLP_BUNDLE_DIGEST"] != "bundle" || e["OLP_BUILD_DIGEST"] != "build" {
				t.Error("invalid runner settings")
			}
			_, _ = fmt.Fprintf(w, `{"id":%q}`, id)
		case "GET /v1/containers":
			_, _ = fmt.Fprintf(w, `[{"id":%q}]`, id)
		case "GET /v1/containers/" + id:
			_, _ = fmt.Fprint(w, `{"state":"exited","exitCode":17}`)
		case "GET /v1/containers/" + id + "/logs?tail=1000":
			_, _ = fmt.Fprint(w, `{"stderr":"oops","truncated":true}`)
		case "DELETE /v1/containers/" + id:
			w.WriteHeader(404)
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	client, err := dockerproxy.NewClient(server.URL, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	var d rt.Driver = rt.NewDockerDriver(client)
	ctx := t.Context()
	if err := d.Health(ctx); err != nil {
		t.Fatal(err)
	}
	stage, err := d.RunStage(ctx, rt.StageSpec{JobID: "job", Token: "stage", Input: protocol.StageInput{Source: "npm:example", IncludePi: true}})
	if err != nil || string(stage) != id {
		t.Fatal(stage, err)
	}
	ref, err := d.StartRunner(ctx, rt.RunnerSpec{Token: "runner", Provider: "p", BundleDigest: "bundle", BuildDigest: "build"})
	if err != nil {
		t.Fatal(err)
	}
	if refs, err := d.ListManaged(ctx); err != nil || !slices.Equal(refs, []rt.ContainerRef{ref}) {
		t.Fatal(refs, err)
	}
	if state, err := d.Inspect(ctx, ref); err != nil || state.ExitCode != 17 || state.State != "exited" {
		t.Fatal(state, err)
	}
	if l, err := d.Logs(ctx, ref, 9999); err != nil || l.Stderr != "oops" || !l.Truncated {
		t.Fatal(l, err)
	}
	if err := d.Stop(ctx, ref); err != nil {
		t.Fatal(err)
	}
}

func checkPod(t *testing.T, p v1.PodSpec, command string) {
	t.Helper()
	sc := p.SecurityContext
	if !*sc.RunAsNonRoot || *sc.RunAsUser != 65532 || sc.SeccompProfile.Type != v1.SeccompProfileTypeRuntimeDefault || *p.AutomountServiceAccountToken || p.RestartPolicy != v1.RestartPolicyNever {
		t.Fatal("unsafe pod")
	}
	c := p.Containers[0]
	s := c.SecurityContext
	if len(p.Containers) != 1 || c.Image != "runner:local" || !slices.Equal(c.Args, []string{command}) || !*s.ReadOnlyRootFilesystem || *s.AllowPrivilegeEscalation || !slices.Equal(s.Capabilities.Drop, []v1.Capability{"ALL"}) {
		t.Fatal("unsafe container")
	}
	if len(c.VolumeMounts) != 3 || len(p.Volumes) != 3 {
		t.Fatal("missing mounts")
	}
	for _, path := range []string{"/work", "/state", "/tmp"} {
		if !slices.ContainsFunc(c.VolumeMounts, func(m v1.VolumeMount) bool {
			return m.MountPath == path && slices.ContainsFunc(p.Volumes, func(v v1.Volume) bool {
				return v.Name == m.Name && v.EmptyDir != nil && v.EmptyDir.Medium == v1.StorageMediumMemory && v.EmptyDir.SizeLimit.Sign() > 0
			})
		}) {
			t.Errorf("missing bounded tmpfs at %s", path)
		}
	}
	for _, resources := range []v1.ResourceList{c.Resources.Requests, c.Resources.Limits} {
		if resources.Cpu().Sign() <= 0 || resources.Memory().Sign() <= 0 {
			t.Error("missing resource bounds")
		}
	}
}

func TestKubernetesDriver(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	client := fake.NewSimpleClientset()
	d, err := rt.NewKubernetesDriver(client, rt.KubernetesConfig{InstallationID: "local", RunnerImage: "runner:local"})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Health(ctx); err != nil {
		t.Fatal(err)
	}
	stage, err := d.RunStage(ctx, rt.StageSpec{JobID: "stage"})
	if err != nil {
		t.Fatal(err)
	}
	ref, err := d.StartRunner(ctx, rt.RunnerSpec{RunnerID: "test"})
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := client.BatchV1().Jobs("olp-plugins").List(ctx, meta.ListOptions{})
	if err != nil || len(jobs.Items) != 1 {
		t.Fatal(err)
	}
	job := jobs.Items[0]
	if *job.Spec.BackoffLimit != 0 || *job.Spec.ActiveDeadlineSeconds != 180 || *job.Spec.TTLSecondsAfterFinished != 120 {
		t.Fatal("invalid stage lifecycle")
	}
	checkPod(t, job.Spec.Template.Spec, "container-stage")
	pods := client.CoreV1().Pods("olp-plugins")
	list, err := pods.List(ctx, meta.ListOptions{})
	if err != nil || len(list.Items) != 1 {
		t.Fatal(err)
	}
	pod := list.Items[0]
	checkPod(t, pod.Spec, "container-serve")
	for _, l := range []map[string]string{pod.Labels, job.Labels, job.Spec.Template.Labels} {
		if l["olp.managed"] != "true" || l["olp.installation"] != "local" {
			t.Fatal(l)
		}
	}
	child := &v1.Pod{ObjectMeta: meta.ObjectMeta{Name: "stage-child", Labels: job.Spec.Template.Labels, OwnerReferences: []meta.OwnerReference{{Controller: new(true), UID: job.UID, Name: job.Name, Kind: "Job"}}},
		Status: v1.PodStatus{ContainerStatuses: []v1.ContainerStatus{{Name: "runner", State: v1.ContainerState{Terminated: &v1.ContainerStateTerminated{ExitCode: 42}}}}}}
	child.Labels["batch.kubernetes.io/job-name"] = job.Name
	if _, err := pods.Create(ctx, child, meta.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if state, err := d.Inspect(ctx, stage); err != nil || state.State != "exited" || state.ExitCode != 42 {
		t.Fatal(state, err)
	}
	client.PrependReactor("get", "pods/log", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, &runtime.Unknown{Raw: []byte(strings.Repeat("a", 300<<10))}, nil
	})
	if l, err := d.Logs(ctx, stage, 10000); err != nil || !l.Truncated || len(l.Stdout) != 256<<10 {
		t.Fatal(len(l.Stdout), err)
	}
	if refs, err := d.ListManaged(ctx); err != nil || len(refs) != 2 || !slices.Contains(refs, stage) || !slices.Contains(refs, ref) {
		t.Fatal(refs, err)
	}
	pod.Labels["olp.installation"] = "other"
	if _, err := pods.Update(ctx, &pod, meta.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Inspect(ctx, ref); !errors.Is(err, rt.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := d.Logs(ctx, ref, 20); !errors.Is(err, rt.ErrNotFound) {
		t.Fatal(err)
	}
	for _, id := range []rt.ContainerRef{ref, stage, stage} {
		if err := d.Stop(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pods.Get(ctx, pod.Name, meta.GetOptions{}); err != nil {
		t.Fatal("removed foreign pod", err)
	}
	if refs, err := d.ListManaged(ctx); err != nil || len(refs) != 0 {
		t.Fatal(refs, err)
	}
}
