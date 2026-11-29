package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// A cluster's API holding the worker's pod, which runs the pods it is
// given as a kubelet would, printing what their command says: "part" for
// the probe of subpaths, which it gives what it asks for, for the probe of
// the network each address refused (7), or reached (0) when open, or hello
// and an error on stderr, exiting 3.
type fakeCluster struct {
	mu   sync.Mutex
	open bool
	// Only pods labelled webapp get through, offline ones fenced: a cluster
	// with one of the two policies missing.
	openWebapp bool
	pods       map[string]map[string]any
	logged     map[string]bool
	deleted    []string
	made       []map[string]any

	// A cluster short of room: how many times each pod is read as pending,
	// the scheduler finding no node for it, before it runs (-1 forever);
	// how many pods made from now on the kubelet turns away, and for what
	// (OutOfcpu unless told); how many requests to make one a quota refuses;
	// and whether the worker's role may make none.
	unschedulable int
	rejections    int
	rejectFor     string
	quota         int
	forbidden     bool
	polled        map[string]int
	rejected      map[string]string
}

// Has the cluster fall short of room as change says, once the worker started.
func (c *fakeCluster) short(change func(*fakeCluster)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change(c)
}

func (c *fakeCluster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer sa-token" {
		http.Error(w, `{"message": "Unauthorized"}`, http.StatusUnauthorized)
		return
	}
	if c.polled == nil {
		c.polled, c.rejected = map[string]int{}, map[string]string{}
	}
	const base = "/api/v1/namespaces/flows/pods"
	name := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, base), "/")
	switch {
	case r.Method == "GET" && name == "worker-0":
		json.NewEncoder(w).Encode(map[string]any{"spec": map[string]any{
			"nodeName":    "node-a",
			"tolerations": []any{map[string]any{"key": "dedicated", "operator": "Equal", "value": "spoletta", "effect": "NoSchedule"}},
			"containers": []any{map[string]any{"volumeMounts": []any{
				map[string]any{"name": "data", "mountPath": filesRoot, "subPath": "files"},
				map[string]any{"name": "data", "mountPath": workspacesRoot, "subPath": "workspaces"},
				map[string]any{"name": "steps", "mountPath": stepsRoot},
				map[string]any{"name": "token", "mountPath": "/var/run/secrets/x"},
			}}},
			"volumes": []any{
				map[string]any{"name": "data", "persistentVolumeClaim": map[string]any{"claimName": "spoletta-data"}},
				map[string]any{"name": "steps", "persistentVolumeClaim": map[string]any{"claimName": "spoletta-steps"}},
				map[string]any{"name": "token", "projected": map[string]any{}},
			},
		}})
	case r.Method == "GET" && name == "":
		json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
	case r.Method == "POST" && name == "" && c.forbidden:
		http.Error(w, `{"message": "pods is forbidden: User \"system:serviceaccount:flows:worker\" cannot create resource \"pods\""}`, http.StatusForbidden)
	case r.Method == "POST" && name == "" && c.quota > 0:
		c.quota--
		http.Error(w, `{"message": "pods \"spoletta-step-x\" is forbidden: exceeded quota: steps, requested: requests.cpu=100m, used: requests.cpu=2, limited: requests.cpu=2"}`, http.StatusForbidden)
	case r.Method == "POST" && name == "":
		var pod map[string]any
		json.NewDecoder(r.Body).Decode(&pod)
		n := pod["metadata"].(map[string]any)["name"].(string)
		c.pods[n] = pod
		c.made = append(c.made, pod)
		if c.rejections > 0 {
			c.rejections--
			c.rejected[n] = cmp.Or(c.rejectFor, "OutOfcpu")
		}
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte("{}"))
	case r.Method == "GET" && strings.HasSuffix(name, "/log"):
		n := strings.TrimSuffix(name, "/log")
		c.logged[n] = true
		container := c.pods[n]["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
		cmd := fmt.Sprint(container["command"])
		var stderrFile string
		for _, e := range container["env"].([]any) {
			if e.(map[string]any)["name"] == "STEP_STDERR" {
				stderrFile = e.(map[string]any)["value"].(string)
			}
		}
		if strings.Contains(cmd, "echo part") {
			w.Write([]byte("part\n"))
			return
		}
		if args := container["command"].([]any); strings.Contains(cmd, "curl") {
			labels := c.pods[n]["metadata"].(map[string]any)["labels"].(map[string]any)
			code := "7"
			if c.open || c.openWebapp && labels[sandboxNetwork] == "webapp" {
				code = "0"
			}
			for i, a := range args {
				if strings.Contains(fmt.Sprint(a), "curl") {
					for _, t := range args[i+2:] {
						fmt.Fprintf(w, "%s %s\n", t, code)
					}
				}
			}
			return
		}
		os.WriteFile(stderrFile, []byte("oops\n"), 0o600)
		w.Write([]byte("hello\n"))
	case r.Method == "GET" && c.rejected[name] != "":
		json.NewEncoder(w).Encode(map[string]any{"status": map[string]any{
			"phase": "Failed", "reason": c.rejected[name],
			"message": "Pod was rejected: Node didn't have enough resource: cpu, requested: 100, used: 3950, capacity: 4000",
		}})
	case r.Method == "GET" && (c.unschedulable < 0 || c.polled[name] < c.unschedulable):
		c.polled[name]++
		json.NewEncoder(w).Encode(map[string]any{"status": map[string]any{"phase": "Pending", "conditions": []any{map[string]any{
			"type": "PodScheduled", "status": "False", "reason": "Unschedulable",
			"message": "0/3 nodes are available: 1 Insufficient cpu, 2 node(s) didn't match Pod's node affinity/selector.",
		}}}})
	case r.Method == "GET":
		state := map[string]any{"running": map[string]any{}}
		if c.logged[name] {
			code := 0
			if spec := fmt.Sprint(c.pods[name]["spec"]); !strings.Contains(spec, "echo part") && !strings.Contains(spec, "curl") {
				code = 3
			}
			state = map[string]any{"terminated": map[string]any{"exitCode": code}}
		}
		json.NewEncoder(w).Encode(map[string]any{"status": map[string]any{"phase": "Running", "containerStatuses": []any{map[string]any{"state": state}}}})
	case r.Method == "DELETE":
		c.deleted = append(c.deleted, name)
		w.Write([]byte("{}"))
	default:
		http.NotFound(w, r)
	}
}

// Points the worker at the fake cluster, as the worker in its pod worker-0.
func kubeSetUp(t *testing.T, cluster *fakeCluster) {
	t.Helper()
	srv := httptest.NewTLSServer(cluster)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.crt")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600)
	os.WriteFile(filepath.Join(dir, "token"), []byte("sa-token\n"), 0o600)
	stepsRoot, workspacesRoot, filesRoot = filepath.Join(dir, "steps"), filepath.Join(dir, "workspaces"), filepath.Join(dir, "files")
	t.Cleanup(func() { stepsRoot, workspacesRoot, filesRoot = os.TempDir(), "/data/workspaces", "/data/files" })
	for k, v := range map[string]string{
		"KUBE_API_URL": srv.URL, "KUBE_CA_FILE": ca, "KUBE_TOKEN_FILE": filepath.Join(dir, "token"),
		"SANDBOX_NAMESPACE": "flows", "POD_NAME": "worker-0", "SANDBOX_IMAGE": "registry.example/spoletta-sandbox:1",
		"SANDBOX_USER": fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), "SANDBOX_RUNTIME": "gvisor",
	} {
		t.Setenv(k, v)
	}
}

func TestKubernetesSandbox(t *testing.T) {
	cluster := &fakeCluster{pods: map[string]map[string]any{}, logged: map[string]bool{}}
	kubeSetUp(t, cluster)
	s, err := newKubeSandbox(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(cluster.made) != 3 {
		t.Fatalf("the probes made %d pods", len(cluster.made))
	}

	ws := filepath.Join(workspacesRoot, "run-3")
	os.MkdirAll(ws, 0o700)
	private, _ := makeStepDir("private-")
	os.WriteFile(filepath.Join(private, "prompt"), []byte("hi"), 0o600)
	var out, errOut bytes.Buffer
	err = s.run(context.Background(), sandboxSpec{
		Cmd: []string{"pi", "-p"}, Stdin: filepath.Join(private, "prompt"), Dir: ws, Env: []string{"A=1", "PATH=/worker/bin"},
		Mounts: []mount{{Path: ws}, {Path: private, ReadOnly: true}}, Egress: "http://step:tok@webapp:8080",
	}, &out, &errOut)
	var exit exitError
	if !errors.As(err, &exit) || exit != 3 || out.String() != "hello\n" || errOut.String() != "oops\n" {
		t.Errorf("ran with %v, printing %q and %q", err, out.String(), errOut.String())
	}
	pod := cluster.made[3]
	spec := pod["spec"].(map[string]any)
	b, _ := json.Marshal(pod)
	for _, want := range []string{
		`"automountServiceAccountToken":false`, `"enableServiceLinks":false`, `"runtimeClassName":"gvisor"`,
		`"matchFields":[{"key":"metadata.name","operator":"In","values":["node-a"]}]`,
		`{"effect":"NoSchedule","key":"dedicated","operator":"Equal","value":"spoletta"}`,
		`{"effect":"NoSchedule","key":"node.kubernetes.io/unschedulable","operator":"Exists"}`,
		`"runAsNonRoot":true`, `"readOnlyRootFilesystem":true`, `"allowPrivilegeEscalation":false`, `"drop":["ALL"]`,
		`"restartPolicy":"Never"`, `"spoletta.sandbox/network":"webapp"`, `"image":"registry.example/spoletta-sandbox:1"`,
		`"mountPath":"` + ws + `","name":"claim-0","readOnly":false,"subPath":"workspaces/run-3"`,
		`"mountPath":"` + private + `","name":"claim-1","readOnly":true,"subPath":"` + filepath.Base(private) + `"`,
		`"claimName":"spoletta-data"`, `"claimName":"spoletta-steps"`,
		`"name":"HTTPS_PROXY","value":"http://step:tok@webapp:8080"`, `"name":"HOME","value":"/tmp"`,
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the pod lacks %s: %s", want, b)
		}
	}
	// On the worker's node through the scheduler, never bound to it, which
	// has the kubelet turn the pod away when the node has no room.
	if strings.Contains(string(b), "/worker/bin") || strings.Contains(string(b), "nodeName") || len(spec["volumes"].([]any)) != 3 {
		t.Errorf("the pod: %s", b)
	}
	// The subpath probe and the first network probe are offline; the second
	// network probe carries the label ordinary steps run with.
	for i, network := range []string{"offline", "offline", "webapp"} {
		probe, _ := json.Marshal(cluster.made[i])
		if !strings.Contains(string(probe), `"spoletta.sandbox/network":"`+network+`"`) {
			t.Errorf("probe pod %d isn't labelled %s: %s", i, network, probe)
		}
	}
	for _, made := range cluster.made[1:3] {
		if !strings.Contains(fmt.Sprint(made["spec"]), "1.1.1.1:443") {
			t.Errorf("the network's probe didn't try the internet: %v", made["spec"])
		}
	}
	if len(cluster.deleted) < 4 {
		t.Errorf("deleted %v, want every pod", cluster.deleted)
	}
}

// A cluster whose offline pods reach the cluster's API and the internet,
// network policies missing or not enforced, keeps the worker from starting,
// unless SANDBOX_NETWORK_PROBE is off.
func TestKubernetesSandboxRefusesANetworkNothingFences(t *testing.T) {
	cluster := &fakeCluster{pods: map[string]map[string]any{}, logged: map[string]bool{}, open: true}
	kubeSetUp(t, cluster)
	_, err := newKubeSandbox(context.Background())
	if err == nil || !strings.Contains(err.Error(), "1.1.1.1:443") || !strings.Contains(err.Error(), "offline") {
		t.Fatalf("started with %v, want refused", err)
	}
	if len(cluster.deleted) < 2 {
		t.Errorf("deleted %v, want the probes' pods", cluster.deleted)
	}

	t.Setenv("SANDBOX_NETWORK_PROBE", "off")
	cluster.made = nil
	if _, err := newKubeSandbox(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(cluster.made) != 1 {
		t.Errorf("with the probe off, made %d pods, want only the probe of subpaths'", len(cluster.made))
	}
}

// A cluster that fences offline pods but lets webapp-labelled ones through,
// one of the two policies missing or too loose, keeps the worker from
// starting too: ordinary steps carry the webapp label.
func TestKubernetesSandboxRefusesWebappPodsNothingFences(t *testing.T) {
	cluster := &fakeCluster{pods: map[string]map[string]any{}, logged: map[string]bool{}, openWebapp: true}
	kubeSetUp(t, cluster)
	_, err := newKubeSandbox(context.Background())
	if err == nil || !strings.Contains(err.Error(), "=webapp") {
		t.Fatalf("started with %v, want refused for the webapp label", err)
	}
}

func newFakeCluster() *fakeCluster {
	return &fakeCluster{pods: map[string]map[string]any{}, logged: map[string]bool{}}
}

// Starts the worker on the fake cluster, waiting and pausing briefly, has
// the cluster fall short of room as short says, and runs a step on it with
// a time limit (none if 0), which the fake has print hello and exit 3; says
// how it ended and the lines the step logged.
func kubeStep(t *testing.T, cluster *fakeCluster, limit time.Duration, short func(*fakeCluster)) ([]string, error) {
	t.Helper()
	polls, retry := kubeRoomPoll, kubeRetry
	kubeRoomPoll, kubeRetry = time.Millisecond, time.Millisecond
	t.Cleanup(func() { kubeRoomPoll, kubeRetry = polls, retry })
	kubeSetUp(t, cluster)
	s, err := newKubeSandbox(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cluster.short(short)
	ws := filepath.Join(workspacesRoot, "run-3")
	os.MkdirAll(ws, 0o700)
	ctx := context.Background()
	if limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	var mu sync.Mutex
	var lines []string
	var out, errOut bytes.Buffer
	err = s.run(ctx, sandboxSpec{
		Cmd: []string{"bash", "script"}, Dir: ws, Mounts: []mount{{Path: ws}},
		Log: func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			lines = append(lines, fmt.Sprintf(format, args...))
		},
	}, &out, &errOut)
	var exit exitError
	if errors.As(err, &exit) && (exit != 3 || out.String() != "hello\n") {
		t.Errorf("ran with %v, printing %q", err, out.String())
	}
	return lines, err
}

// A step whose pod the scheduler can't place yet waits for room, saying so
// in its log, and runs once a node has room.
func TestKubernetesSandboxWaitsForRoom(t *testing.T) {
	cluster := newFakeCluster()
	lines, err := kubeStep(t, cluster, 0, func(c *fakeCluster) { c.unschedulable = 3 })
	var exit exitError
	if !errors.As(err, &exit) {
		t.Fatalf("ran with %v", err)
	}
	log := strings.Join(lines, "\n")
	if !strings.Contains(log, "waiting for room on the cluster for the step's pod: 0/3 nodes are available: 1 Insufficient cpu") ||
		!strings.Contains(log, "the step's pod started after waiting") {
		t.Errorf("logged %q", log)
	}
	if len(cluster.made) != 4 {
		t.Errorf("made %d pods, want the probes' and one for the step", len(cluster.made))
	}
}

// A pod the kubelet turns away for want of room, or a quota refuses to
// make, before anything of it ran, is made again until one runs, each
// turned away deleted.
func TestKubernetesSandboxMakesATurnedAwayPodAgain(t *testing.T) {
	cluster := newFakeCluster()
	lines, err := kubeStep(t, cluster, 0, func(c *fakeCluster) { c.quota, c.rejections = 1, 2 })
	var exit exitError
	if !errors.As(err, &exit) {
		t.Fatalf("ran with %v", err)
	}
	if len(cluster.made) != 6 {
		t.Fatalf("made %d pods, want the probes' and three for the step", len(cluster.made))
	}
	for _, away := range cluster.made[3:5] {
		name := away["metadata"].(map[string]any)["name"].(string)
		if !slices.Contains(cluster.deleted, name) {
			t.Errorf("%s, turned away, wasn't deleted: %v", name, cluster.deleted)
		}
		if cluster.logged[name] {
			t.Errorf("%s, turned away, was followed", name)
		}
	}
	if log := strings.Join(lines, "\n"); !strings.Contains(log, "exceeded quota: steps, requested: requests.cpu=100m") {
		t.Errorf("logged %q", log)
	}
}

// A step still waiting for room when its time runs out fails saying so, its
// pending pod deleted.
func TestKubernetesSandboxGivesUpWaitingForRoomWithItsTime(t *testing.T) {
	cluster := newFakeCluster()
	_, err := kubeStep(t, cluster, 200*time.Millisecond, func(c *fakeCluster) { c.unschedulable = -1 })
	var room noRoomError
	if !errors.As(err, &room) || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "1 Insufficient cpu") {
		t.Fatalf("ended with %v, want a deadline waiting for room", err)
	}
	if said := waitedForRoom(err); !strings.Contains(said, "waiting all along for room on the cluster: 0/3 nodes are available") {
		t.Errorf("the step's error would say %q", said)
	}
	if notStarted(err) {
		t.Error("a step out of time waiting for room reads as one that couldn't start")
	}
	pending := cluster.made[3]["metadata"].(map[string]any)["name"].(string)
	if len(cluster.made) != 4 || !slices.Contains(cluster.deleted, pending) {
		t.Errorf("made %d pods, deleted %v, want the pending one deleted", len(cluster.made), cluster.deleted)
	}
}

// A step waits for room as long as it may, kubeRoomWait, and then fails
// saying why, as one that couldn't start, its time left: its pod pending
// all along, or turned away each time it is made again.
func TestKubernetesSandboxGivesUpWaitingForRoom(t *testing.T) {
	wait := kubeRoomWait
	kubeRoomWait = 100 * time.Millisecond
	t.Cleanup(func() { kubeRoomWait = wait })

	cluster := newFakeCluster()
	_, err := kubeStep(t, cluster, 0, func(c *fakeCluster) { c.unschedulable = -1 })
	var room noRoomError
	if !errors.As(err, &room) || errors.Is(err, context.DeadlineExceeded) || !notStarted(err) ||
		!strings.Contains(err.Error(), "no room on the cluster after waiting 0s: 0/3 nodes are available: 1 Insufficient cpu") {
		t.Fatalf("pending, ended with %v, want it to give up waiting for room", err)
	}
	pending := cluster.made[3]["metadata"].(map[string]any)["name"].(string)
	if len(cluster.made) != 4 || !slices.Contains(cluster.deleted, pending) {
		t.Errorf("pending, made %d pods, deleted %v, want the pending one deleted", len(cluster.made), cluster.deleted)
	}

	cluster = newFakeCluster()
	_, err = kubeStep(t, cluster, 0, func(c *fakeCluster) { c.rejections = 1 << 20 })
	if !errors.As(err, &room) || !strings.Contains(err.Error(), "OutOfcpu: Pod was rejected") {
		t.Fatalf("turned away, ended with %v, want it to give up waiting for room", err)
	}
	if len(cluster.made) < 5 {
		t.Errorf("turned away, made %d pods, want the step's made again", len(cluster.made))
	}
	for _, away := range cluster.made[3:] {
		if name := away["metadata"].(map[string]any)["name"].(string); !slices.Contains(cluster.deleted, name) {
			t.Errorf("%s, turned away, wasn't deleted", name)
		}
	}
}

// A refusal that waiting won't mend, such as the worker's role not letting
// it make pods, or a pod failing for another reason than room, fails the
// step at once, with no time limit to end a wait.
func TestKubernetesSandboxFailsAtOnceWhenWaitingWontHelp(t *testing.T) {
	_, err := kubeStep(t, newFakeCluster(), 0, func(c *fakeCluster) { c.forbidden = true })
	var room noRoomError
	if err == nil || errors.As(err, &room) || !strings.Contains(err.Error(), "cannot create resource") {
		t.Errorf("forbidden, ended with %v", err)
	}

	cluster := newFakeCluster()
	_, err = kubeStep(t, cluster, 0, func(c *fakeCluster) { c.rejections, c.rejectFor = 1, "NodeAffinity" })
	if err == nil || !strings.Contains(err.Error(), "the step's pod failed: NodeAffinity") || len(cluster.made) != 4 {
		t.Errorf("rejected for its node's labels, ended with %v, making %d pods", err, len(cluster.made))
	}
}
