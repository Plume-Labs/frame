package inference

import (
	"cmp"
	"context"
	_ "embed"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
	"github.com/hearthrack/hearthrack/internal/services/provider"
)

// A pinned model is loaded by path, from the directory llama.cpp's cache keeps for a
// commit: unlike -hf, which asks the repository what its main branch is now. Changing
// the commit takes two approvals, of the same kind as any other change: one to have a
// Job fetch its files while the server goes on, one to restart the server on them. The
// files it had stay, so undoing that takes no download.
//
// A placed instance (placement.go) is fetched the same way, without the first approval:
// it asked for that model, and there is no server to leave as it was.
//
// The Job is the only record of what was fetched: without it, it is fetched again, which
// costs no more than checking the files. The manager itself calls no one.
//
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;delete

const (
	// filesLabel is, on a Job and its pod, the files it fetches. The pod has none of
	// the server's labels: its Service must not select it.
	filesLabel = "services.hearthrack.com/model-files"
	hfHost     = "https://huggingface.co"
	// fetchMarginMiB is left free on the volume.
	fetchMarginMiB = 1024
	// fetchDeadline ends a Job that hangs: it holds the volume on its node.
	fetchDeadline = 12 * time.Hour
	// A placed instance's download is slowed: at full speed it stalls whatever else
	// shares the disks behind its volume.
	downloadParam        = "downloadMiBps"
	defaultDownloadMiBps = 15
	// maxParts bounds the files of a split model.
	maxParts = "00099"
	// maxFetchName leaves room for the code and the pod's suffix.
	maxFetchName = 30
)

//go:embed fetch.sh
var fetchScript string

var splitPart = regexp.MustCompile(`^(.*)-([0-9]{5})-of-([0-9]{5})\.gguf$`)

func hfRepository(m model) string {
	repo, _, _ := strings.Cut(m.HFRepo, ":")
	return repo
}

// snapshotPath is where llama.cpp's cache has a file of the model's commit.
func snapshotPath(m model, file string) string {
	return fmt.Sprintf("%s/models--%s/snapshots/%s/%s",
		modelMountPath, strings.Replace(hfRepository(m), "/", "--", 1), m.HFRevision, file)
}

// revisionFiles are the files of the commit the model needs.
func revisionFiles(m model) []string {
	files := []string{m.HFFile}
	if part := splitPart.FindStringSubmatch(m.HFFile); part != nil {
		n, _ := strconv.Atoi(part[3])
		for i := 2; i <= n; i++ {
			files = append(files, fmt.Sprintf("%s-%05d-of-%s.gguf", part[1], i, part[3]))
		}
	}
	if m.MMProj != "" {
		files = append(files, m.MMProj)
	}
	return files
}

// loadsOtherFiles says whether a pinned model needs files the server does not run on.
func loadsOtherFiles(m model, has, wants []string) bool {
	a, b := parseArgs(has), parseArgs(wants)
	return m.HFRevision != "" && (!slices.Equal(a["--model"], b["--model"]) ||
		len(b["--mmproj"]) > 0 && !slices.Equal(a["--mmproj"], b["--mmproj"]))
}

// losesImages says whether a server that may find its vision projector by itself would
// be left without one, by a model that does not ask for that.
func losesImages(has, wants []string) bool {
	a, b := parseArgs(has), parseArgs(wants)
	_, finds := a["--hf-repo"]
	_, hadNone := a["--no-mmproj"]
	_, none := b["--no-mmproj"]
	return finds && !hadNone && !none && len(b["--mmproj"]) == 0
}

// downloadRate is the MiB per second a placed instance downloads at, and 0, no limit,
// for any other.
func downloadRate(svc *servicesv1beta1.HearthService) int64 {
	params := provider.Params(svc.Spec.Parameters)
	if params[placementParam] == "" {
		return 0
	}
	if n, err := strconv.ParseInt(params[downloadParam], 10, 64); err == nil && n > 0 {
		return n
	}
	return defaultDownloadMiBps
}

// download brings a placed pinned model's files before its server is made or changed,
// and says why that waits. A server that runs is left as it is meanwhile.
func (p *Provider) download(
	ctx context.Context, svc *servicesv1beta1.HearthService, cacheName string, m model, args []string,
) (*provider.Result, error) {
	var d appsv1.Deployment
	if err := p.client.Get(ctx, client.ObjectKeyFromObject(svc), &d); client.IgnoreNotFound(err) != nil {
		return nil, fmt.Errorf("reading Deployment %s/%s: %w", svc.Namespace, svc.Name, err)
	}
	ro := rolloutOf(svc)
	ro.Pending = nil
	// What the server already loads needs no download, recorded or not.
	if c := d.Spec.Template.Spec.Containers; len(c) > 0 && !loadsOtherFiles(m, c[0].Args, args) {
		return nil, nil
	}
	// The Job's pod is made like the server's, which may not exist yet. Nothing here is
	// written to the Deployment.
	d.Namespace, d.Name = svc.Namespace, svc.Name
	d.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"app": svc.Name}}
	spec := &d.Spec.Template.Spec
	spec.NodeSelector = map[string]string{serviceClassLabel: string(svc.Spec.ServiceClass)}
	setPodSecurityContext(spec)
	setOwnVolumeGroup(spec)
	if len(spec.Containers) == 0 {
		spec.Containers = []corev1.Container{{}}
	}
	missing, err := p.fetch(ctx, svc, &d, cacheName, m)
	if err != nil || missing == nil {
		return nil, err
	}
	ro.Pending = missing.pending
	reason := "Downloading"
	if missing.pending != nil {
		reason = "DownloadFailed"
	}
	return &provider.Result{Reason: reason, Message: missing.message}, nil
}

// unfetched is why the files of a model are not there yet.
type unfetched struct {
	message string
	// pending is the download to approve, nil for one that runs.
	pending *servicesv1beta1.RolloutPending
}

// fetch has the model's files brought to the cache, once that is approved, which a
// placed instance's first try needs not. It returns nil when they are there.
func (p *Provider) fetch(
	ctx context.Context, svc *servicesv1beta1.HearthService, d *appsv1.Deployment, cacheName string, m model,
) (*unfetched, error) {
	files := revisionFiles(m)
	key := shortHash("%q %q %q %q", cacheName, hfRepository(m), m.HFRevision, files)
	var jobs batchv1.JobList
	if err := p.client.List(ctx, &jobs, client.InNamespace(svc.Namespace), client.MatchingLabels{filesLabel: key}); err != nil {
		return nil, fmt.Errorf("listing the downloads of %s/%s: %w", svc.Namespace, svc.Name, err)
	}
	var last *batchv1.Job
	for i := range jobs.Items {
		j := &jobs.Items[i]
		if metav1.IsControlledBy(j, svc) && j.DeletionTimestamp == nil &&
			(last == nil || last.CreationTimestamp.Before(&j.CreationTimestamp)) {
			last = j
		}
	}

	placed := downloadRate(svc) > 0
	var record *servicesv1beta1.RolloutDownload
	if ro := svc.Status.Rollout; ro != nil && ro.FailedDownload != nil && ro.FailedDownload.Files == key {
		record = ro.FailedDownload
	}

	running := &unfetched{message: fmt.Sprintf(
		"the files of %s at %s are being fetched; the server is not touched until they are there", m.HFRepo, m.HFRevision)}
	code := shortHash("%q %q", svc.UID, key)
	failure := ""
	if last != nil {
		switch {
		case hasCondition(last, batchv1.JobComplete):
			if record != nil {
				svc.Status.Rollout.FailedDownload = nil
			}
			return nil, nil
		case !hasCondition(last, batchv1.JobFailed):
			return running, nil
		}
		// Another approval for another try.
		code = shortHash("%q %q %q", svc.UID, key, last.UID)
		message, err := p.fetchFailure(ctx, last)
		if err != nil {
			return nil, err
		}
		failure = "fetching the model's files failed: " + message + ". "
		// A placement's first try is unasked: the failure must outlive the Job.
		if placed {
			record = &servicesv1beta1.RolloutDownload{Files: key, Code: code, Message: message}
			rolloutOf(svc).FailedDownload = record
		}
	} else if record != nil {
		code, failure = record.Code, "fetching the model's files failed: "+record.Message+". "
	}
	unasked := placed && last == nil && record == nil
	if unasked || string(svc.Spec.Parameters[acceptChangesParam]) == code {
		if busy, err := p.stopOtherDownloads(ctx, svc, key, last); err != nil || busy {
			return running, err
		}
		job, err := p.fetchJob(ctx, svc, d, cacheName, m, files, key, code)
		if err != nil {
			return nil, err
		}
		if err := p.client.Create(ctx, job); err != nil && !apierrors.IsAlreadyExists(err) {
			return nil, fmt.Errorf("creating Job %s/%s: %w", job.Namespace, job.Name, err)
		}
		if last != nil {
			err := p.client.Delete(ctx, last, client.PropagationPolicy(metav1.DeletePropagationBackground))
			if client.IgnoreNotFound(err) != nil {
				return nil, fmt.Errorf("deleting Job %s/%s: %w", last.Namespace, last.Name, err)
			}
		}
		if record != nil {
			svc.Status.Rollout.FailedDownload = nil
		}
		return running, nil
	}
	change := fmt.Sprintf("download: %s at %s, whichever of %s the volume does not have, while the server goes on",
		m.HFRepo, m.HFRevision, strings.Join(files, ", "))
	return &unfetched{
		message: fmt.Sprintf("%sthe server is left as it is; to fetch what the model says, set parameters.acceptChanges to %q: %s",
			failure, code, change),
		pending: &servicesv1beta1.RolloutPending{Code: code, Changes: []string{change}},
	}, nil
}

// stopOtherDownloads deletes the HearthService's downloads that have not ended, and says
// whether one may still write: two never do at once on a volume. In the foreground, a
// Job stays until its pod is gone.
func (p *Provider) stopOtherDownloads(
	ctx context.Context, svc *servicesv1beta1.HearthService, key string, last *batchv1.Job,
) (bool, error) {
	var jobs batchv1.JobList
	// Uncached: a Job made a moment ago counts.
	if err := p.apiReader.List(ctx, &jobs, client.InNamespace(svc.Namespace), client.HasLabels{filesLabel}); err != nil {
		return false, fmt.Errorf("listing the downloads of %s/%s: %w", svc.Namespace, svc.Name, err)
	}
	busy := false
	for i := range jobs.Items {
		j := &jobs.Items[i]
		ended := hasCondition(j, batchv1.JobComplete) || hasCondition(j, batchv1.JobFailed)
		if !metav1.IsControlledBy(j, svc) || (last != nil && j.UID == last.UID && j.Name == last.Name) ||
			(ended && j.DeletionTimestamp == nil) {
			continue
		}
		busy = true
		// One of the same files is this download, which the cache does not show yet.
		if j.DeletionTimestamp == nil && j.Labels[filesLabel] != key {
			err := p.client.Delete(ctx, j, client.PropagationPolicy(metav1.DeletePropagationForeground))
			if client.IgnoreNotFound(err) != nil {
				return false, fmt.Errorf("deleting Job %s/%s: %w", j.Namespace, j.Name, err)
			}
		}
	}
	return busy, nil
}

func hasCondition(j *batchv1.Job, t batchv1.JobConditionType) bool {
	return slices.ContainsFunc(j.Status.Conditions, func(c batchv1.JobCondition) bool {
		return c.Type == t && c.Status == corev1.ConditionTrue
	})
}

// fetchFailure is what the script said last.
func (p *Provider) fetchFailure(ctx context.Context, j *batchv1.Job) (string, error) {
	var pods corev1.PodList
	if err := p.client.List(ctx, &pods, client.InNamespace(j.Namespace),
		client.MatchingLabels{batchv1.JobNameLabel: j.Name}); err != nil {
		return "", fmt.Errorf("listing the pods of Job %s/%s: %w", j.Namespace, j.Name, err)
	}
	for i := range pods.Items {
		for _, cs := range pods.Items[i].Status.ContainerStatuses {
			if t := cs.State.Terminated; t != nil && strings.TrimSpace(t.Message) != "" {
				msg := strings.TrimSpace(t.Message)
				return strings.ToValidUTF8(msg[:min(len(msg), terminationMessageLimit)], ""), nil
			}
		}
	}
	for _, c := range j.Status.Conditions {
		if c.Type == batchv1.JobFailed {
			return cmp.Or(c.Message, c.Reason), nil
		}
	}
	return "for no reason given", nil
}

// fetchJob runs fetch.sh beside the server, as its user, without the card.
func (p *Provider) fetchJob(
	ctx context.Context, svc *servicesv1beta1.HearthService, d *appsv1.Deployment, cacheName string, m model,
	files []string, key, code string,
) (*batchv1.Job, error) {
	server := &d.Spec.Template.Spec
	labels := map[string]string{filesLabel: key}
	name := strings.Trim(strings.ReplaceAll(svc.Name[:min(len(svc.Name), maxFetchName)], ".", "-"), "-")
	deadline := fetchDeadline
	env := append([]corev1.EnvVar{
		{Name: "HF", Value: hfHost},
		{Name: "REPO", Value: hfRepository(m)},
		{Name: "REVISION", Value: m.HFRevision},
		{Name: "FILES", Value: strings.Join(files, " ")},
		{Name: "CACHE", Value: modelMountPath},
		{Name: "MARGIN_MIB", Value: strconv.Itoa(fetchMarginMiB)},
		{Name: "RESULT", Value: corev1.TerminationMessagePathDefault},
	}, cpuOnlyEnv...)
	if rate := downloadRate(svc); rate > 0 {
		env = append(env, corev1.EnvVar{Name: "RATE", Value: strconv.FormatInt(rate, 10)})
		// Twice what the weights take at that rate: the projector, and the checks.
		deadline = max(deadline, time.Duration(2*diskMiB(m)/rate)*time.Second)
	}
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: name + "-files-" + code, Namespace: svc.Namespace, Labels: labels},
		Spec: batchv1.JobSpec{
			// The script tries again by itself what is worth it.
			BackoffLimit:          new(int32(0)),
			ActiveDeadlineSeconds: new(int64(deadline / time.Second)),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: new(false),
					EnableServiceLinks:           new(false),
					NodeSelector:                 server.NodeSelector,
					Tolerations:                  server.Tolerations,
					ImagePullSecrets:             server.ImagePullSecrets,
					SecurityContext:              userOf(server),
					Volumes: []corev1.Volume{{Name: modelCacheVolumeName, VolumeSource: corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: cacheName},
					}}},
					Containers: []corev1.Container{{
						Name:  "fetch",
						Image: cmp.Or(m.Image, image), // the server's
						// The kubelet expands $(NAME) only for a variable, and the script has none so.
						Command:      []string{"sh", "-c", fetchScript},
						Env:          env,
						VolumeMounts: []corev1.VolumeMount{{Name: modelCacheVolumeName, MountPath: modelMountPath}},
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU: resource.MustParse(cpuRequest), corev1.ResourceMemory: resource.MustParse(memoryRequest),
							},
							Limits: corev1.ResourceList{
								corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("512Mi"),
							},
						},
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: new(false),
							ReadOnlyRootFilesystem:   new(true),
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
					}},
				},
			},
		},
	}
	// A volume one node may mount at a time is on the server's.
	var pods corev1.PodList
	if err := p.client.List(ctx, &pods, client.InNamespace(d.Namespace), client.MatchingLabels(d.Spec.Selector.MatchLabels)); err != nil {
		return nil, fmt.Errorf("listing pods for %s/%s: %w", d.Namespace, d.Name, err)
	}
	for i := range pods.Items {
		if node := pods.Items[i].Spec.NodeName; node != "" && pods.Items[i].DeletionTimestamp == nil {
			job.Spec.Template.Spec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
				RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
					MatchFields: []corev1.NodeSelectorRequirement{{
						Key: metav1.ObjectNameField, Operator: corev1.NodeSelectorOpIn, Values: []string{node},
					}},
				}}},
			}}
			break
		}
	}
	return job, controllerutil.SetControllerReference(svc, job, p.client.Scheme())
}

// userOf is who the server runs as, which is who may write to its volume, and nothing
// else of what it may do.
func userOf(server *corev1.PodSpec) *corev1.PodSecurityContext {
	out := &corev1.PodSecurityContext{SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}}
	if s := server.SecurityContext; s != nil {
		out.RunAsUser, out.RunAsGroup, out.SELinuxOptions = s.RunAsUser, s.RunAsGroup, s.SELinuxOptions
		out.FSGroup, out.FSGroupChangePolicy, out.SupplementalGroups = s.FSGroup, s.FSGroupChangePolicy, s.SupplementalGroups
	}
	if s := server.Containers[0].SecurityContext; s != nil {
		if s.RunAsUser != nil {
			out.RunAsUser = s.RunAsUser
		}
		if s.RunAsGroup != nil {
			out.RunAsGroup = s.RunAsGroup
		}
		if s.SELinuxOptions != nil {
			out.SELinuxOptions = s.SELinuxOptions
		}
	}
	return out
}
