package runtime

import (
	"cmp"
	"context"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/code/runner/dockerproxy"
	batch "k8s.io/api/batch/v1"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/api/validate/content"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
)

type KubernetesConfig struct{ Namespace, InstallationID, RunnerImage string }
type KubernetesDriver struct {
	client           kubernetes.Interface
	namespace, image string
	owner            labels.Set
}

func NewKubernetesDriver(client kubernetes.Interface, c KubernetesConfig) (*KubernetesDriver, error) {
	ns := cmp.Or(c.Namespace, "olp-plugins")
	if client == nil || len(validation.IsDNS1123Label(ns)) != 0 || !dockerproxy.ValidImage(c.RunnerImage) ||
		c.InstallationID == "" || len(content.IsLabelValue(c.InstallationID)) != 0 {
		return nil, errors.New("invalid Kubernetes runtime configuration")
	}
	return &KubernetesDriver{client, ns, c.RunnerImage, labels.Set{"olp.managed": "true", "olp.installation": c.InstallationID}}, nil
}

func (*KubernetesDriver) Kind() string { return "kubernetes" }
func (d *KubernetesDriver) Health(ctx context.Context) error {
	opts := meta.ListOptions{LabelSelector: d.owner.String(), Limit: 1}
	if _, err := d.client.CoreV1().Pods(d.namespace).List(ctx, opts); err != nil {
		return err
	}
	_, err := d.client.BatchV1().Jobs(d.namespace).List(ctx, opts)
	return err
}

func (d *KubernetesDriver) pod(arg string, env map[string]string, scale int64) v1.PodSpec {
	vars := make([]v1.EnvVar, 0, len(env))
	for _, k := range slices.Sorted(maps.Keys(env)) {
		vars = append(vars, v1.EnvVar{Name: k, Value: env[k]})
	}
	var volumes []v1.Volume
	var mounts []v1.VolumeMount
	for _, m := range []struct {
		name string
		size int64
	}{{"work", 256}, {"state", 64}, {"tmp", 64}} {
		dir := &v1.EmptyDirVolumeSource{
			Medium:    v1.StorageMediumMemory,
			SizeLimit: resource.NewQuantity(scale*m.size<<20, resource.BinarySI),
		}
		volumes = append(volumes, v1.Volume{Name: m.name, VolumeSource: v1.VolumeSource{EmptyDir: dir}})
		mounts = append(mounts, v1.VolumeMount{Name: m.name, MountPath: "/" + m.name})
	}
	resources := func(milliCPU, memoryMiB int64) v1.ResourceList {
		return v1.ResourceList{
			v1.ResourceCPU:    *resource.NewMilliQuantity(milliCPU*scale, resource.DecimalSI),
			v1.ResourceMemory: *resource.NewQuantity(memoryMiB*scale<<20, resource.BinarySI),
		}
	}
	return v1.PodSpec{
		AutomountServiceAccountToken: new(false),
		RestartPolicy:                v1.RestartPolicyNever,
		SecurityContext: &v1.PodSecurityContext{
			RunAsNonRoot:   new(true),
			RunAsUser:      new(int64(65532)),
			RunAsGroup:     new(int64(65532)),
			FSGroup:        new(int64(65532)),
			SeccompProfile: &v1.SeccompProfile{Type: v1.SeccompProfileTypeRuntimeDefault},
		},
		Volumes: volumes,
		Containers: []v1.Container{{
			Name: "runner", Image: d.image, Args: []string{arg},
			Env: vars, VolumeMounts: mounts,
			SecurityContext: &v1.SecurityContext{
				ReadOnlyRootFilesystem:   new(true),
				AllowPrivilegeEscalation: new(false),
				Capabilities:             &v1.Capabilities{Drop: []v1.Capability{"ALL"}},
			},
			Resources: v1.ResourceRequirements{
				Requests: resources(100, 128),
				Limits:   resources(1000, 512),
			},
		}},
	}
}

func (d *KubernetesDriver) metadata(name string) meta.ObjectMeta {
	return meta.ObjectMeta{Name: name, Labels: maps.Clone(d.owner)}
}

func (d *KubernetesDriver) RunStage(ctx context.Context, s StageSpec) (ContainerRef, error) {
	name := "olp-stage-" + uuid.NewString()
	j := &batch.Job{
		ObjectMeta: d.metadata(name),
		Spec: batch.JobSpec{
			BackoffLimit:            new(int32(0)),
			ActiveDeadlineSeconds:   new(int64(180)),
			TTLSecondsAfterFinished: new(int32(120)),
			Template: v1.PodTemplateSpec{
				ObjectMeta: d.metadata(""),
				Spec:       d.pod("container-stage", s.env(), 2),
			},
		},
	}
	if _, err := d.client.BatchV1().Jobs(d.namespace).Create(ctx, j, meta.CreateOptions{}); err != nil {
		return "", err
	}
	return ContainerRef("job/" + name), nil
}

func (d *KubernetesDriver) StartRunner(ctx context.Context, s RunnerSpec) (ContainerRef, error) {
	name := "olp-runner-" + uuid.NewString()
	p := &v1.Pod{ObjectMeta: d.metadata(name), Spec: d.pod("container-serve", s.env(), 1)}
	if _, err := d.client.CoreV1().Pods(d.namespace).Create(ctx, p, meta.CreateOptions{}); err != nil {
		return "", err
	}
	return ContainerRef("pod/" + name), nil
}

func (d *KubernetesDriver) ListManaged(ctx context.Context) ([]ContainerRef, error) {
	opts := meta.ListOptions{LabelSelector: d.owner.String()}
	jobs, err := d.client.BatchV1().Jobs(d.namespace).List(ctx, opts)
	if err != nil {
		return nil, err
	}
	pods, err := d.client.CoreV1().Pods(d.namespace).List(ctx, opts)
	if err != nil {
		return nil, err
	}
	var refs []ContainerRef
	for _, j := range jobs.Items {
		refs = append(refs, ContainerRef("job/"+j.Name))
	}
	for _, p := range pods.Items {
		if meta.GetControllerOf(&p) == nil {
			refs = append(refs, ContainerRef("pod/"+p.Name))
		}
	}
	return refs, nil
}

func (d *KubernetesDriver) owned(ctx context.Context, ref ContainerRef) (meta.Object, error) {
	kind, name, _ := strings.Cut(string(ref), "/")
	if len(validation.IsDNS1123Subdomain(name)) != 0 {
		return nil, ErrNotFound
	}
	var obj meta.Object
	var err error
	switch kind {
	case "job":
		obj, err = d.client.BatchV1().Jobs(d.namespace).Get(ctx, name, meta.GetOptions{})
	case "pod":
		obj, err = d.client.CoreV1().Pods(d.namespace).Get(ctx, name, meta.GetOptions{})
	default:
		return nil, ErrNotFound
	}
	if apierrors.IsNotFound(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if !d.owner.AsSelector().Matches(labels.Set(obj.GetLabels())) || meta.GetControllerOf(obj) != nil {
		return nil, ErrNotFound
	}
	return obj, nil
}

func (d *KubernetesDriver) Stop(ctx context.Context, ref ContainerRef) error {
	obj, err := d.owned(ctx, ref)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	opts := meta.DeleteOptions{Preconditions: &meta.Preconditions{UID: new(obj.GetUID())}, PropagationPolicy: new(meta.DeletePropagationBackground)}
	if _, ok := obj.(*batch.Job); ok {
		err = d.client.BatchV1().Jobs(d.namespace).Delete(ctx, obj.GetName(), opts)
	} else {
		err = d.client.CoreV1().Pods(d.namespace).Delete(ctx, obj.GetName(), opts)
	}
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func (d *KubernetesDriver) resolve(ctx context.Context, ref ContainerRef) (*v1.Pod, ContainerState, error) {
	obj, err := d.owned(ctx, ref)
	if err != nil {
		return nil, ContainerState{}, err
	}
	if p, ok := obj.(*v1.Pod); ok {
		return p, podState(p), nil
	}
	job, ok := obj.(*batch.Job)
	if !ok {
		return nil, ContainerState{}, ErrNotFound
	}
	pods, err := d.client.CoreV1().Pods(d.namespace).List(ctx, meta.ListOptions{LabelSelector: d.owner.String() + ",batch.kubernetes.io/job-name=" + job.Name})
	if err != nil {
		return nil, ContainerState{}, err
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		if meta.IsControlledBy(p, job) {
			return p, podState(p), nil
		}
	}
	if job.Status.Failed > 0 {
		return nil, ContainerState{"exited", 1}, nil
	}
	if job.Status.Succeeded > 0 {
		return nil, ContainerState{"exited", 0}, nil
	}
	return nil, ContainerState{"pending", 0}, nil
}

func podState(p *v1.Pod) ContainerState {
	for _, s := range p.Status.ContainerStatuses {
		if term := s.State.Terminated; term != nil && s.Name == "runner" {
			return ContainerState{"exited", int(term.ExitCode)}
		}
	}
	switch p.Status.Phase {
	case v1.PodSucceeded:
		return ContainerState{"exited", 0}
	case v1.PodFailed:
		return ContainerState{"exited", 1}
	case v1.PodRunning:
		return ContainerState{"running", 0}
	default:
		return ContainerState{"pending", 0}
	}
}

func (d *KubernetesDriver) Inspect(ctx context.Context, ref ContainerRef) (ContainerState, error) {
	_, state, err := d.resolve(ctx, ref)
	return state, err
}

const logLimit = 256 << 10

func (d *KubernetesDriver) Logs(ctx context.Context, ref ContainerRef, tail int) (Logs, error) {
	pod, _, err := d.resolve(ctx, ref)
	if err != nil {
		return Logs{}, err
	}
	if pod == nil {
		return Logs{}, ErrNotFound
	}
	opts := &v1.PodLogOptions{
		Container: "runner", TailLines: new(int64(tailLines(tail))), LimitBytes: new(int64(logLimit + 1)),
	}
	stream, err := d.client.CoreV1().Pods(d.namespace).GetLogs(pod.Name, opts).Stream(ctx)
	if err != nil {
		return Logs{}, err
	}
	defer func() { _ = stream.Close() }()
	data, err := io.ReadAll(io.LimitReader(stream, logLimit+1))
	return Logs{Stdout: string(data[:min(len(data), logLimit)]), Truncated: len(data) > logLimit}, err
}
