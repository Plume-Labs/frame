package inference

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hearthrackv1beta1 "github.com/hearthrack/hearthrack/api/hearthrack/v1beta1"
	servicesv1beta1 "github.com/hearthrack/hearthrack/api/services/v1beta1"
)

var (
	oldRevision = strings.Repeat("a", 40)
	newRevision = strings.Repeat("b", 40)
)

const (
	firstPart = "Q4/moe-00001-of-00002.gguf"
	projector = "mmproj-F16.gguf"
)

func (r *rollout) pin(revision string) {
	r.t.Helper()
	r.setModel(func(m *servicesv1beta1.InferenceModelSpec) {
		m.HFRevision, m.HFFile, m.MMProj = revision, firstPart, projector
	})
}

func (r *rollout) jobs() []batchv1.Job {
	r.t.Helper()
	var l batchv1.JobList
	if err := r.c.List(context.Background(), &l); err != nil {
		r.t.Fatal(err)
	}
	return l.Items
}

// end finishes the one download that runs.
func (r *rollout) end(how batchv1.JobConditionType) batchv1.Job {
	r.t.Helper()
	jobs := r.jobs()
	if len(jobs) != 1 {
		r.t.Fatalf("%d downloads", len(jobs))
	}
	j := jobs[0]
	j.UID = "job-1"
	j.Status.Conditions = []batchv1.JobCondition{{Type: how, Status: corev1.ConditionTrue, Message: "a reason"}}
	if err := r.update(&j); err != nil {
		r.t.Fatal(err)
	}
	return j
}

// fetched approves the download, and has it end well.
func (r *rollout) fetched() {
	r.t.Helper()
	r.approve()
	r.reconcile("TemplateDiffers")
	r.end(batchv1.JobComplete)
}

func pinnedPath(revision, file string) string {
	return "/models/models--example-org--example-moe-GGUF/snapshots/" + revision + "/" + file
}

// What a restart loads is in the arguments: a commit's own path, and nothing that asks
// the repository what it has now.
func TestAPinnedModelIsLoadedByPath(t *testing.T) {
	r := newRollout(t, false)
	r.pin(oldRevision)
	m, err := r.p.lookup("example-moe")
	if err != nil {
		t.Fatal(err)
	}
	args := parseArgs(serverArgs("example-moe", m, 4096))
	for flag, want := range map[string]string{
		"--model": pinnedPath(oldRevision, firstPart), "--mmproj": pinnedPath(oldRevision, projector),
		"--alias": "example-org/example-moe-GGUF:Q4_K_M",
	} {
		if !slices.Equal(args[flag], []string{want}) {
			t.Errorf("%s %q, want %q", flag, args[flag], want)
		}
	}
	if _, follows := args["--hf-repo"]; follows {
		t.Error("it still follows the repository")
	}
	if got := revisionFiles(m); !slices.Equal(got, []string{firstPart, "Q4/moe-00002-of-00002.gguf", projector}) {
		t.Errorf("needs %q", got)
	}
}

func TestAPinIsFetchedThenLoadedEachOnApproval(t *testing.T) {
	r := newRollout(t, false)
	r.reconcile("Adopted")
	before := r.deployment()
	r.pin(oldRevision)
	r.approve() // reconciles, and checks nothing was written
	if len(r.jobs()) != 0 {
		t.Fatal("downloading without approval")
	}
	r.reconcile("TemplateDiffers")
	job := r.jobs()[0]
	r.wantWrites("create " + job.Name)
	r.reconcile("TemplateDiffers")
	r.wantWrites()
	if ro := r.svc.Status.Rollout; ro.Pending != nil {
		t.Fatalf("to approve while it downloads: %+v", ro.Pending)
	}
	r.end(batchv1.JobComplete)

	// The download's approval is not the restart's.
	r.reconcile("TemplateDiffers")
	r.wantWrites()
	if r.deployment().ResourceVersion != before.ResourceVersion {
		t.Fatal("the server was changed")
	}
	r.approve()
	r.reconcile("Adopted")
	r.bumpGeneration()
	if got := parseArgs(r.args())["--model"]; !slices.Equal(got, []string{pinnedPath(oldRevision, firstPart)}) {
		t.Fatalf("loads %q", got)
	}
	// What runs needs no download, recorded or not: the Job may go.
	if err := r.c.Delete(context.Background(), &job); err != nil {
		t.Fatal(err)
	}
	r.restart()
	r.reconcile("Adopted")
	r.wantWrites()
	// Nor does another setting of it.
	r.svc.Spec.Parameters[threadsParam] = "7"
	r.approve()
	if changes := r.svc.Status.Rollout.Pending.Changes; len(changes) != 1 || !strings.HasPrefix(changes[0], "--threads") {
		t.Fatal(changes)
	}
}

func TestARevisionThatFailsGoesBackWithNoDownload(t *testing.T) {
	r := newRollout(t, false)
	r.reconcile("Adopted")
	r.pin(oldRevision)
	r.fetched()
	r.approve()
	r.reconcile("Adopted")
	r.bumpGeneration()
	good := r.args()

	r.pin(newRevision)
	if err := r.c.DeleteAllOf(context.Background(), &batchv1.Job{}, client.InNamespace(r.svc.Namespace)); err != nil {
		t.Fatal(err)
	}
	r.fetched()
	r.approve()
	r.ready(0)
	r.reconcile(rolloutInProgressReason)
	r.bumpGeneration()
	if slices.Equal(r.args(), good) {
		t.Fatal("not applied")
	}
	r.age(31 * time.Minute)
	r.reconcile("RollingBack")
	r.reconcile("RolledBack")
	r.wantWrites("update chat")
	if !slices.Equal(r.args(), good) {
		t.Fatalf("back to %v", r.args())
	}
	if len(r.jobs()) != 1 {
		t.Fatal("going back downloaded")
	}
}

func TestAFailedDownloadSaysWhyAndIsTriedAgainOnApproval(t *testing.T) {
	r := newRollout(t, false)
	r.reconcile("Adopted")
	before := r.deployment()
	r.pin(oldRevision)
	r.approve()
	r.reconcile("TemplateDiffers")
	failed := r.end(batchv1.JobFailed)
	if err := r.c.Create(context.Background(), &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "fetch", Namespace: r.svc.Namespace, Labels: map[string]string{batchv1.JobNameLabel: failed.Name}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Message: "not enough room\n"}},
		}}},
	}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if msg := r.reconcile("TemplateDiffers"); !strings.Contains(msg, "not enough room. ") {
			t.Fatal(msg)
		}
		r.wantWrites()
	}
	r.approve()
	r.reconcile("TemplateDiffers")
	if jobs := r.jobs(); len(jobs) != 1 || jobs[0].Name == failed.Name {
		t.Fatalf("%+v", jobs)
	}
	if r.deployment().ResourceVersion != before.ResourceVersion {
		t.Fatal("the server was changed")
	}
}

func TestTheDownloadRunsBesideTheServerWithoutItsCard(t *testing.T) {
	r := newRollout(t, false)
	var pod corev1.Pod
	if err := r.c.Get(context.Background(), client.ObjectKey{Namespace: r.svc.Namespace, Name: "pod"}, &pod); err != nil {
		t.Fatal(err)
	}
	pod.Spec.NodeName = "gpu-node"
	if err := r.update(&pod); err != nil {
		t.Fatal(err)
	}
	d := r.deployment()
	d.Spec.Template.Spec.Containers[0].SecurityContext = &corev1.SecurityContext{RunAsUser: new(int64(7)), Privileged: new(true)}
	if err := r.update(d); err != nil {
		t.Fatal(err)
	}
	r.pin(oldRevision)
	r.approve()
	r.reconcile("TemplateDiffers")
	job := r.jobs()[0]
	spec := job.Spec.Template.Spec
	c := spec.Containers[0]
	if at := spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0].MatchFields[0]; !slices.Equal(at.Values, []string{"gpu-node"}) {
		t.Errorf("on %v", at)
	}
	if _, gpu := c.Resources.Limits[gpuResource]; gpu || spec.RuntimeClassName != nil {
		t.Error("it takes the card")
	}
	if *spec.SecurityContext.RunAsUser != 7 || c.SecurityContext.Privileged != nil || *spec.AutomountServiceAccountToken {
		t.Errorf("%+v %+v", spec.SecurityContext, c.SecurityContext)
	}
	if spec.Volumes[0].PersistentVolumeClaim.ClaimName != "chat-models" {
		t.Errorf("%+v", spec.Volumes)
	}
	var service corev1.Service
	if err := r.c.Get(context.Background(), client.ObjectKeyFromObject(r.svc), &service); err != nil {
		t.Fatal(err)
	}
	for _, selector := range []map[string]string{service.Spec.Selector, d.Spec.Selector.MatchLabels} {
		if labels.SelectorFromSet(selector).Matches(labels.Set(job.Spec.Template.Labels)) {
			t.Errorf("%v selects the download's pod", selector)
		}
	}
	if slices.ContainsFunc(c.Env, func(e corev1.EnvVar) bool { return e.Name == "RATE" }) {
		t.Error("an adopted server's download is slowed")
	}
	if !metav1.IsControlledBy(&job, r.svc) {
		t.Error("it outlives the HearthService")
	}
}

// A Job anyone made does not stand for a download.
func TestOnlyItsOwnDownloadCounts(t *testing.T) {
	r := newRollout(t, false)
	r.pin(oldRevision)
	r.fetched()
	j := r.jobs()[0]
	j.OwnerReferences = nil
	if err := r.update(&j); err != nil {
		t.Fatal(err)
	}
	r.svc.Spec.Parameters[acceptChangesParam] = ""
	r.approve()
	if c := r.svc.Status.Rollout.Pending.Changes; len(c) != 1 || !strings.HasPrefix(c[0], "download:") {
		t.Fatal(c)
	}
}

func TestLosingImagesIsSaidBeforeTheRestart(t *testing.T) {
	says := func(params map[string]hearthrackv1beta1.ParameterValue, mmproj string) bool {
		r := newRollout(t, false)
		maps.Copy(r.svc.Spec.Parameters, params)
		r.setModel(func(m *servicesv1beta1.InferenceModelSpec) {
			m.HFRevision, m.HFFile, m.MMProj = oldRevision, "moe.gguf", mmproj
		})
		r.fetched()
		r.reconcile("TemplateDiffers")
		return slices.ContainsFunc(r.svc.Status.Rollout.Pending.Changes, func(c string) bool { return strings.HasPrefix(c, "images:") })
	}
	if !says(nil, "") || says(nil, projector) || says(map[string]hearthrackv1beta1.ParameterValue{imagesParam: no}, "") {
		t.Fatal("it must be said when the model forgets its projector, and only then")
	}
}

func TestAPinIsNotForASharedCache(t *testing.T) {
	r := newRollout(t, false)
	r.pin(oldRevision)
	m, err := r.p.lookup("example-moe")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.p.sizeOf(map[string]string{"model": "example-moe"}, m); err == nil || !strings.Contains(err.Error(), "placement") {
		t.Fatal(err)
	}
	for file, ok := range map[string]bool{
		"m.gguf": true, firstPart: true, "m-00002-of-00002.gguf": false, "m-00001-of-00100.gguf": false,
	} {
		m.HFFile = file
		if err := ValidateModel(servicesv1beta1.InferenceModelSpec(m)); (err == nil) != ok {
			t.Errorf("%s: %v", file, err)
		}
	}
}

// Adoption refuses a flag it cannot say, and these it now writes.
func TestAPinnedServerCanBeAdoptedAgain(t *testing.T) {
	a := newAdoption(t, func(d *appsv1.Deployment, _ *servicesv1beta1.HearthService, m *servicesv1beta1.InferenceModel) {
		m.Spec.HFRevision, m.Spec.HFFile, m.Spec.MMProj = oldRevision, firstPart, projector
		d.Spec.Template.Spec.Containers[0].Args = serverArgs(m.Name, model(m.Spec), m.Spec.ContextLength)
	})
	a.reconcile("Adopted")
	a.wantWrites()
}

// hub is a Hugging Face with one revision.
type hub struct {
	*httptest.Server
	files map[string]string
	gets  []string
	cut   int // bytes of a download before it breaks, once
}

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func newHub(t *testing.T) *hub {
	h := &hub{files: map[string]string{
		firstPart: strings.Repeat("one", 1000), "Q4/moe-00002-of-00002.gguf": strings.Repeat("two", 1000), projector: "eyes",
	}}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		name, found := strings.CutPrefix(req.URL.Path, "/example-org/example-moe-GGUF/resolve/"+oldRevision+"/")
		body, ok := h.files[name]
		if !found || !ok {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("X-Repo-Commit", oldRevision)
		w.Header().Set("X-Linked-Size", strconv.Itoa(len(body)))
		w.Header().Set("X-Linked-ETag", `"`+sum(body)+`"`)
		if req.Method == http.MethodHead {
			w.WriteHeader(http.StatusFound)
			return
		}
		h.gets = append(h.gets, name+" "+req.Header.Get("Range"))
		if h.cut > 0 {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			_, _ = w.Write([]byte(body[:h.cut]))
			h.cut = 0
			return
		}
		http.ServeContent(w, req, "", time.Time{}, strings.NewReader(body))
	}))
	t.Cleanup(h.Close)
	return h
}

const cacheDir = "models--example-org--example-moe-GGUF"

// run runs the script as the Job does, and returns what it says last.
func (h *hub) run(t *testing.T, cache string, env ...string) (string, error) {
	t.Helper()
	result := filepath.Join(t.TempDir(), "result")
	cmd := exec.Command("sh", "-c", fetchScript)
	cmd.Env = append(os.Environ(), append([]string{"HF=" + h.URL, "REPO=example-org/example-moe-GGUF", "REVISION=" + oldRevision,
		"FILES=" + strings.Join([]string{firstPart, "Q4/moe-00002-of-00002.gguf", projector}, " "),
		"CACHE=" + cache, "MARGIN_MIB=0", "RESULT=" + result, "PAUSE=0"}, env...)...)
	out, err := cmd.CombinedOutput()
	said, _ := os.ReadFile(result)
	if len(said) == 0 {
		t.Fatalf("it said nothing: %s %v", out, err)
	}
	return string(said), err
}

func (h *hub) wantAll(t *testing.T, cache string) {
	t.Helper()
	for name, body := range h.files {
		got, err := os.ReadFile(filepath.Join(cache, cacheDir, "snapshots", oldRevision, name))
		if err != nil || string(got) != body {
			t.Errorf("%s: %d bytes, %v", name, len(got), err)
		}
		if to, err := os.Readlink(filepath.Join(cache, cacheDir, "snapshots", oldRevision, name)); err != nil || !strings.HasPrefix(to, "../../") {
			t.Errorf("%s -> %q, %v: llama.cpp links to a blob", name, to, err)
		}
	}
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFetchBringsWhatIsMissingAndTouchesNothingElse(t *testing.T) {
	h, cache := newHub(t), t.TempDir()
	ref := filepath.Join(cache, cacheDir, "refs", "main")
	write(t, ref, newRevision)
	shared := h.files["Q4/moe-00002-of-00002.gguf"]
	write(t, filepath.Join(cache, cacheDir, "blobs", sum(shared)), shared)
	if said, err := h.run(t, cache); err != nil {
		t.Fatal(said, err)
	}
	h.wantAll(t, cache)
	if len(h.gets) != 2 {
		t.Errorf("downloaded %q", h.gets)
	}
	if got, _ := os.ReadFile(ref); string(got) != newRevision {
		t.Error("refs/main moved")
	}
	// All there: nothing to download, and no room to ask for.
	h.gets = nil
	if said, err := h.run(t, cache, "MARGIN_MIB=999999999"); err != nil || len(h.gets) > 0 {
		t.Fatal(said, err, h.gets)
	}
}

func TestTheRateReachesCurl(t *testing.T) {
	real, err := exec.LookPath("curl")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "args")
	shim := fmt.Sprintf("#!/bin/sh\necho \"$*\" >>%q\nexec %q \"$@\"\n", log, real)
	if err := os.WriteFile(filepath.Join(dir, "curl"), []byte(shim), 0o700); err != nil { //nolint:gosec // it is run
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for rate, want := range map[string]bool{"3": true, "": false} {
		if err := os.WriteFile(log, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		h := newHub(t)
		if said, err := h.run(t, t.TempDir(), "RATE="+rate); err != nil {
			t.Fatal(said, err)
		}
		args, err := os.ReadFile(log)
		if err != nil || strings.Contains(string(args), "--limit-rate 3M -") != want ||
			strings.Contains(string(args), "--limit-rate") != want {
			t.Errorf("RATE=%q: %s %v", rate, args, err)
		}
	}
}

func TestFetchRefusesBeforeDownloadingWithoutRoom(t *testing.T) {
	h, cache := newHub(t), t.TempDir()
	said, err := h.run(t, cache, "MARGIN_MIB=999999999")
	if exit := new(exec.ExitError); !errors.As(err, &exit) || !strings.Contains(said, "not enough room") {
		t.Fatal(said, err)
	}
	if len(h.gets) > 0 {
		t.Fatalf("downloaded %q", h.gets)
	}
}

func TestFetchResumes(t *testing.T) {
	h, cache := newHub(t), t.TempDir()
	h.cut = 1200
	if said, err := h.run(t, cache); err != nil {
		t.Fatal(said, err)
	}
	h.wantAll(t, cache)
	if !slices.Contains(h.gets, firstPart+" bytes=1200-") {
		t.Errorf("started over: %q", h.gets)
	}
}

func TestFetchLinksNothingItCouldNotCheck(t *testing.T) {
	h, cache := newHub(t), t.TempDir()
	// The right size, the wrong content, and not the script's to remove.
	bad := filepath.Join(cache, cacheDir, "blobs", sum(h.files[projector]))
	write(t, bad, "eyeS")
	said, err := h.run(t, cache)
	if err == nil || !strings.Contains(said, fmt.Sprintf("%s is not the file", projector)) {
		t.Fatal(said, err)
	}
	if _, err := os.Stat(bad); err != nil {
		t.Error("it removed a file that was there")
	}
	if _, err := os.Stat(filepath.Join(cache, cacheDir, "snapshots", oldRevision)); err == nil {
		t.Error("half a revision is there")
	}
	if said, err := h.run(t, t.TempDir(), "REVISION="+newRevision); err == nil || !strings.Contains(said, "nothing was downloaded") {
		t.Fatal(said, err)
	}
}
