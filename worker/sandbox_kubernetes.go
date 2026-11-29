package main

// The kubernetes sandbox: each step's program runs in a pod of its own,
// made through the cluster's API with the worker's service account, which
// may create, read, follow the log of and delete pods in its namespace
// (SANDBOX_NAMESPACE, else its own), and nothing else; see docs/SANDBOX.md.
// The pod runs as SANDBOX_USER, non-root, with a read-only root, every
// capability dropped, no privilege escalation, the runtime's default
// seccomp profile, memory and CPU limits, a memory-backed /tmp, no service
// account token and no service links, and with SANDBOX_RUNTIME a runtime
// class, such as gVisor's.
//
// It sees only the step's own directories: each is a part of one of the
// persistent volume claims the worker mounts, found by reading the
// worker's own pod (POD_NAME, else its hostname), mounted at the same path
// with a subPath. Claims that can be mounted on one node only keep the
// step's pod on the worker's node, unless SANDBOX_SAME_NODE is false. The
// worker runs as the steps' user, so what it makes is theirs.
//
// A pod goes through the scheduler, which holds it pending while no node it
// may run on has room for it, and the step waits for room for 2 minutes at
// most, within its time limit, saying so in its log; one the kubelet or a
// resource quota turns away before it ran is made again every 5 seconds
// meanwhile (see start).
//
// The network is the cluster's to fence: steps' pods carry the label
// spoletta.sandbox/network, webapp for those that may reach the webapp and
// offline for those that may reach nothing, which network policies (in
// docs/SANDBOX.md) hold them to. Nothing in a pod's spec can hold it to
// them: without the policies, or a CNI that enforces them, a step's pod
// reaches whatever pods reach, the cluster's metadata service, other pods
// and the internet. So as it starts, the worker checks an offline pod
// reaches nothing (see probeNetwork), and doesn't start if it does. A pod's
// stdout comes from its log, which interleaves stderr, so stderr goes to a
// file of the worker's instead.
//
// Without the API, or the worker's own pod's claims, the worker doesn't
// start; pods it started and didn't delete, the worker stopping meanwhile,
// carry its name in a label and are deleted as it starts.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	serviceAccountDir = "/var/run/secrets/kubernetes.io/serviceaccount"
	sandboxWorker     = "spoletta.sandbox/worker"
	sandboxNetwork    = "spoletta.sandbox/network"
)

// A part of a claim the worker mounts at a directory.
type claimPart struct {
	claim, sub string
}

type kubeSandbox struct {
	containerConfig
	api, namespace, self, node string
	tokenFile                  string
	client                     *http.Client
	// The worker's directories that are claims, by where they are mounted.
	claims map[string]claimPart
	// The worker's own pod's tolerations, which a step's pod on its node
	// takes too, so it may go where the worker went.
	tolerations []json.RawMessage
}

// How often the worker reads a step's pod while it starts, and while the
// cluster has no room for it; how long it pauses before making a pod again
// that was turned away; and how long a step waits for room at most.
var (
	kubePoll     = 500 * time.Millisecond
	kubeRoomPoll = 2 * time.Second
	kubeRetry    = 5 * time.Second
	kubeRoomWait = 2 * time.Minute
)

func newKubeSandbox(ctx context.Context) (sandbox, error) {
	c, err := readContainerConfig()
	if err != nil {
		return nil, err
	}
	s := &kubeSandbox{containerConfig: c, tokenFile: envOr("KUBE_TOKEN_FILE", serviceAccountDir+"/token")}
	s.api = os.Getenv("KUBE_API_URL")
	if s.api == "" {
		host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
		if host == "" {
			return nil, errors.New("not in a Kubernetes cluster: KUBERNETES_SERVICE_HOST isn't set, nor KUBE_API_URL")
		}
		s.api = "https://" + net.JoinHostPort(host, port)
	}
	pool := x509.NewCertPool()
	if ca, err := os.ReadFile(envOr("KUBE_CA_FILE", serviceAccountDir+"/ca.crt")); err == nil {
		pool.AppendCertsFromPEM(ca)
	} else {
		return nil, fmt.Errorf("the cluster's certificate: %w", err)
	}
	s.client = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
	s.namespace = os.Getenv("SANDBOX_NAMESPACE")
	if s.namespace == "" {
		b, err := os.ReadFile(serviceAccountDir + "/namespace")
		if err != nil {
			return nil, errors.New("SANDBOX_NAMESPACE isn't set, and the service account's namespace can't be read")
		}
		s.namespace = strings.TrimSpace(string(b))
	}
	s.self = os.Getenv("POD_NAME")
	if s.self == "" {
		s.self, _ = os.Hostname()
	}
	var pod struct {
		Spec struct {
			NodeName    string            `json:"nodeName"`
			Tolerations []json.RawMessage `json:"tolerations"`
			Containers  []struct {
				VolumeMounts []struct {
					Name      string `json:"name"`
					MountPath string `json:"mountPath"`
					SubPath   string `json:"subPath"`
				} `json:"volumeMounts"`
			} `json:"containers"`
			Volumes []struct {
				Name                  string `json:"name"`
				PersistentVolumeClaim *struct {
					ClaimName string `json:"claimName"`
				} `json:"persistentVolumeClaim"`
			} `json:"volumes"`
		} `json:"spec"`
	}
	if err := s.call(ctx, http.MethodGet, s.pods()+"/"+url.PathEscape(s.self), nil, &pod); err != nil {
		return nil, fmt.Errorf("read the worker's own pod %q (POD_NAME): %w", s.self, err)
	}
	if os.Getenv("SANDBOX_SAME_NODE") != "false" {
		s.node, s.tolerations = pod.Spec.NodeName, pod.Spec.Tolerations
	}
	claimOf := map[string]string{}
	for _, v := range pod.Spec.Volumes {
		if v.PersistentVolumeClaim != nil {
			claimOf[v.Name] = v.PersistentVolumeClaim.ClaimName
		}
	}
	s.claims = map[string]claimPart{}
	for _, ct := range pod.Spec.Containers {
		for _, m := range ct.VolumeMounts {
			if claim, ok := claimOf[m.Name]; ok {
				s.claims[m.MountPath] = claimPart{claim, m.SubPath}
			}
		}
	}
	volumes := map[string]string{}
	for dest, p := range s.claims {
		volumes[dest] = p.claim
	}
	if err := checkVolumes(volumes); err != nil {
		return nil, err
	}
	s.sweep(ctx)
	if err := probeSubpaths(s); err != nil {
		return nil, err
	}
	if os.Getenv("SANDBOX_NETWORK_PROBE") == "off" {
		log.Printf("worker: WARNING: SANDBOX_NETWORK_PROBE is off, so nothing checks that network policies keep steps' pods from the cluster and the internet")
	} else if err := s.probeNetwork(); err != nil {
		return nil, err
	}
	log.Printf("worker: steps run in pods of %s in the namespace %s, as %s", s.image, s.namespace, s.user)
	return s, nil
}

// The address an offline pod tries besides the cluster's API: a public one
// that answers on 443 from anywhere with the internet.
var networkProbeTargets = []string{"1.1.1.1:443"}

// Checks network policies hold steps' pods to what their label allows: a
// pod of each label tries to connect to the cluster's API and to a public
// address on the internet, and if either pod gets through to either target
// the worker doesn't start. An offline pod the policies must keep from
// everything; a webapp pod they must keep to the webapp and the cluster's
// DNS, so neither may reach these targets. Probing both catches a cluster
// with only one of the two policies, which would fence review-less commits
// but leave every ordinary step open. A connection that fails has two
// causes, a policy refusing it or nothing answering there, so the targets
// are ones that answer a pod in a cluster without policies: the API is what
// every pod reaches through the kubernetes service, and the public address
// answers whoever reaches the internet. The worker doesn't know the
// webapp's address, which steps are given by the webapp, so it isn't tried.
// A cluster where the API is fenced off some other way and the internet
// unreachable passes without proving its policies; one whose operator knows
// its policies hold, the probe failing for another reason, sets
// SANDBOX_NETWORK_PROBE=off. The probes' pods are deleted as a step's is,
// and swept with them if the worker stops meanwhile.
func (s *kubeSandbox) probeNetwork() error {
	targets := slices.Clone(networkProbeTargets)
	if u, err := url.Parse(s.api); err == nil && u.Host != "" {
		port := u.Port()
		if port == "" {
			port = "443"
		}
		targets = append([]string{net.JoinHostPort(u.Hostname(), port)}, targets...)
	}
	for _, offline := range []bool{true, false} {
		if err := s.probeNetworkAs(offline, targets); err != nil {
			return err
		}
	}
	return nil
}

// Probes one of the labels: offline, or with offline false the webapp one.
func (s *kubeSandbox) probeNetworkAs(offline bool, targets []string) error {
	label := "webapp"
	if offline {
		label = "offline"
	}
	// curl says why it didn't get through: 6 the name didn't resolve, 7 the
	// connection was refused or unreachable, 28 it timed out; the shell's 126
	// and 127 that there is no curl to run. Anything else, TLS failing or an
	// HTTP error included, means it connected.
	const script = `for t; do
	curl --noproxy '*' -sk --connect-timeout 5 --max-time 10 -o /dev/null "https://$t/"
	echo "$t $?"
done`
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var out, errOut bytes.Buffer
	err := s.run(ctx, sandboxSpec{Cmd: append([]string{"/bin/sh", "-c", script, "sh"}, targets...), Dir: "/tmp", Offline: offline}, &out, &errOut)
	if err != nil {
		return fmt.Errorf("the probe of steps' network didn't run (%v %s); SANDBOX_NETWORK_PROBE=off skips it", err, strings.TrimSpace(errOut.String()))
	}
	codes := map[string]string{}
	for _, line := range strings.Split(out.String(), "\n") {
		if t, code, ok := strings.Cut(strings.TrimSpace(line), " "); ok {
			codes[t] = code
		}
	}
	var reached []string
	for _, t := range targets {
		switch code, ok := codes[t]; {
		case !ok:
			return fmt.Errorf("the probe of steps' network said nothing of %s (%s); SANDBOX_NETWORK_PROBE=off skips it", t, strings.TrimSpace(out.String()))
		case code == "126" || code == "127":
			return fmt.Errorf("the probe of steps' network can't run curl in %s; SANDBOX_NETWORK_PROBE=off skips it", s.image)
		case code != "6" && code != "7" && code != "28":
			reached = append(reached, t)
		}
	}
	if len(reached) > 0 {
		return fmt.Errorf("a step's pod labelled %s=%s reached %s: no network policy holds steps' pods, or the cluster's network doesn't enforce them, so steps would reach the cluster and the internet; apply the policies in docs/SANDBOX.md", sandboxNetwork, label, strings.Join(reached, " and "))
	}
	return nil
}

func (s *kubeSandbox) pods() string {
	return "/api/v1/namespaces/" + url.PathEscape(s.namespace) + "/pods"
}

// The claim holding path, and where in it path is.
func (s *kubeSandbox) claimOf(path string) (claimPart, error) {
	best := ""
	for dest := range s.claims {
		if (path == dest || strings.HasPrefix(path, dest+"/")) && len(dest) > len(best) {
			best = dest
		}
	}
	if best == "" {
		return claimPart{}, fmt.Errorf("%s is on none of the worker's claims", path)
	}
	rel, _ := filepath.Rel(best, path)
	p := s.claims[best]
	if rel != "." {
		p.sub = filepath.Join(p.sub, rel)
	}
	return p, nil
}

// Deletes the pods of steps the worker started and never deleted.
func (s *kubeSandbox) sweep(ctx context.Context) {
	var left struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		} `json:"items"`
	}
	selector := url.QueryEscape(sandboxWorker + "=" + labelValue(s.self))
	if err := s.call(ctx, http.MethodGet, s.pods()+"?labelSelector="+selector, nil, &left); err != nil {
		log.Printf("worker: list steps' pods left behind: %v", err)
		return
	}
	for _, p := range left.Items {
		s.remove(p.Metadata.Name, 0)
	}
	if len(left.Items) > 0 {
		log.Printf("worker: deleted %d steps' pods left behind", len(left.Items))
	}
}

func (s *kubeSandbox) remove(name string, grace int) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	err := s.call(ctx, http.MethodDelete, s.pods()+"/"+name, map[string]any{"gracePeriodSeconds": grace, "propagationPolicy": "Background"}, nil)
	var refused apiError
	if err != nil && !(errors.As(err, &refused) && refused.code == http.StatusNotFound) {
		log.Printf("worker: delete the step's pod %s: %v", name, err)
	}
}

// A label's value: at most 63 letters, digits, -, _ and .
func labelValue(s string) string {
	s = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			return r
		}
		return '-'
	}, s)
	if len(s) > 63 {
		s = s[:63]
	}
	return strings.Trim(s, "-_.")
}

func (s *kubeSandbox) run(ctx context.Context, spec sandboxSpec, stdout, stderr io.Writer) error {
	// The pod's log is its stdout and its stderr together, so its stderr
	// goes to a file of the step's, read once it is over.
	errDir, err := makeStepDir("private-stderr-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(errDir)
	errFile := filepath.Join(errDir, "stderr")
	spec.Mounts = append(slices.Clone(spec.Mounts), mount{Path: errDir})
	name, err := s.start(ctx, spec, errFile)
	if err != nil {
		return err
	}
	defer s.remove(name, 0)
	copyStderr := func() {
		if b, err := readNoFollow(errFile); err == nil {
			stderr.Write(b)
		}
	}
	// Stopping the step deletes its pod: pi gets to stop its tools first.
	stopped := make(chan struct{})
	defer close(stopped)
	go func() {
		select {
		case <-ctx.Done():
			grace := 0
			if spec.Graceful {
				grace = 10
			}
			s.remove(name, grace)
		case <-stopped:
		}
	}()
	bg := context.WithoutCancel(ctx)
	logs, err := s.request(bg, http.MethodGet, s.pods()+"/"+name+"/log?follow=true&container=step", nil)
	if err != nil {
		return fmt.Errorf("follow the step's pod: %w", err)
	}
	_, err = io.Copy(stdout, bufio.NewReader(logs.Body))
	logs.Body.Close()
	if ctx.Err() != nil {
		copyStderr()
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("read the step's pod: %w", err)
	}
	code, err := s.until(ctx, name, true, nil)
	copyStderr()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	if code != 0 {
		return exitError(code)
	}
	return nil
}

// Makes the step's pod and waits until its container runs, returning the
// pod's name. A pod the cluster has no room for waits: the scheduler holds
// it pending until a node it may run on has room, as other steps end, and
// one turned away before anything of it ran, by the kubelet (OutOfcpu,
// OutOfpods) or by a resource quota of the namespace
// or the API asking for fewer requests, is made again every kubeRetry.
// Never once its container ran, so a script never runs twice. It waits for
// room kubeRoomWait at most, and only as long as ctx lets it, the step's
// time limit, which the tokens a step is given are made to last for; what
// keeps it waiting goes to the step's log, and a noRoomError says why it
// gave up, or why it still waited once ctx ended.
func (s *kubeSandbox) start(ctx context.Context, spec sandboxSpec, errFile string) (string, error) {
	wait := &roomWait{say: spec.Log}
	for {
		pod, err := s.podSpec(spec, errFile)
		if err != nil {
			return "", err
		}
		name := pod["metadata"].(map[string]any)["name"].(string)
		if err := s.call(ctx, http.MethodPost, s.pods(), pod, nil); err != nil {
			why, ok := roomRefusal(err)
			if !ok || ctx.Err() != nil {
				return "", wait.over(ctx, fmt.Errorf("make the step's pod: %w", err))
			}
			wait.note(why)
		} else if _, err := s.until(ctx, name, false, wait); err != nil {
			s.remove(name, 0)
			var away turnedAway
			if !errors.As(err, &away) {
				return "", wait.over(ctx, err)
			}
			wait.note(string(away))
		} else {
			wait.started()
			return name, nil
		}
		if err := wait.tooLong(); err != nil {
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", wait.over(ctx, ctx.Err())
		case <-time.After(kubeRetry):
		}
	}
}

// What has kept a step's pod from starting, while it waits for room.
type roomWait struct {
	// The step's log, if any.
	say func(format string, args ...any)
	// When it first had to wait, and last said so; the latest reason.
	since, said time.Time
	why         string
}

// Notes why the pod waits, saying so as it starts to and once a minute after.
func (w *roomWait) note(why string) {
	if w == nil {
		return
	}
	now := time.Now()
	if w.since.IsZero() {
		w.since = now
	}
	w.why = why
	if w.say == nil || now.Sub(w.said) < time.Minute {
		return
	}
	if w.said.IsZero() {
		w.say("waiting for room on the cluster for the step's pod: %s", why)
	} else {
		w.say("still waiting for room on the cluster for the step's pod, for %s: %s", now.Sub(w.since).Round(time.Second), why)
	}
	w.said = now
}

func (w *roomWait) started() {
	if w.say != nil && !w.since.IsZero() {
		w.say("the step's pod started after waiting %s for room", time.Since(w.since).Round(time.Second))
	}
}

// A noRoomError once the pod has waited for room as long as it may.
func (w *roomWait) tooLong() error {
	if w == nil || w.since.IsZero() || time.Since(w.since) < kubeRoomWait {
		return nil
	}
	return noRoomError{why: w.why, waited: time.Since(w.since)}
}

// The error a wait ends with: ctx's, saying why, if ctx ended while the pod
// waited for room; else err.
func (w *roomWait) over(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil && !w.since.IsZero():
		return noRoomError{why: w.why, waited: time.Since(w.since), err: ctx.Err()}
	case ctx.Err() != nil:
		return ctx.Err()
	}
	return err
}

// A pod the kubelet turned away before its container ran, for want of room
// that may come; says why.
type turnedAway string

func (t turnedAway) Error() string { return "the step's pod was turned away: " + string(t) }

// Whether a pod failing for reason was turned away by its node's kubelet as
// it came, for want of room that may come: a resource the pods on the node
// have taken (OutOfcpu, OutOfmemory, OutOfpods, OutOfephemeral-storage), or
// a device manager not admitting it. Never Evicted, which a pod that ran may
// be too; the scheduler keeps pods off a node under pressure anyway.
func kubeletTurnedAway(reason string) bool {
	return strings.HasPrefix(reason, "OutOf") || reason == "UnexpectedAdmissionError"
}

// Whether the cluster's API refused to make a pod for want of room that may
// come, and why: a resource quota of the namespace used up, or too many
// requests. Any other refusal, such as a role not letting the worker make
// pods, fails the step at once.
func roomRefusal(err error) (string, bool) {
	var refused apiError
	if !errors.As(err, &refused) {
		return "", false
	}
	switch i := strings.Index(refused.message, "exceeded quota"); {
	case refused.code == http.StatusForbidden && i >= 0:
		return refused.message[i:], true
	case refused.code == http.StatusTooManyRequests:
		return "the cluster's API asks for fewer requests: " + refused.message, true
	}
	return "", false
}

// Waits until the pod's container runs, or with ended until it is over,
// and returns its exit status then; fails when the pod can't start. While
// it waits to run, a pod the scheduler can't place is noted in wait, and one
// the kubelet turned away is a turnedAway.
func (s *kubeSandbox) until(ctx context.Context, name string, ended bool, wait *roomWait) (int, error) {
	for {
		var pod struct {
			Status struct {
				Phase      string `json:"phase"`
				Reason     string `json:"reason"`
				Message    string `json:"message"`
				Conditions []struct {
					Type    string `json:"type"`
					Status  string `json:"status"`
					Reason  string `json:"reason"`
					Message string `json:"message"`
				} `json:"conditions"`
				ContainerStatuses []struct {
					State struct {
						Waiting *struct {
							Reason  string `json:"reason"`
							Message string `json:"message"`
						} `json:"waiting"`
						Running    *struct{} `json:"running"`
						Terminated *struct {
							ExitCode int    `json:"exitCode"`
							Reason   string `json:"reason"`
						} `json:"terminated"`
					} `json:"state"`
				} `json:"containerStatuses"`
			} `json:"status"`
		}
		if err := s.call(ctx, http.MethodGet, s.pods()+"/"+name, nil, &pod); err != nil {
			return 0, fmt.Errorf("read the step's pod: %w", err)
		}
		for _, c := range pod.Status.ContainerStatuses {
			switch {
			case c.State.Terminated != nil:
				if c.State.Terminated.Reason == "OOMKilled" {
					return c.State.Terminated.ExitCode, fmt.Errorf("the step ran out of memory (SANDBOX_MEMORY_MB)")
				}
				return c.State.Terminated.ExitCode, nil
			case c.State.Running != nil && !ended:
				return 0, nil
			case c.State.Waiting != nil:
				switch c.State.Waiting.Reason {
				case "ErrImagePull", "ImagePullBackOff", "InvalidImageName", "CreateContainerConfigError", "CreateContainerError":
					return 0, fmt.Errorf("the step's pod can't start: %s: %s", c.State.Waiting.Reason, c.State.Waiting.Message)
				}
			}
		}
		// Waiting to run, a container that ran or runs returned above, so
		// a pod failing now never ran anything.
		if pod.Status.Phase == "Failed" {
			if !ended && kubeletTurnedAway(pod.Status.Reason) {
				return 0, turnedAway(strings.TrimSpace(pod.Status.Reason + ": " + pod.Status.Message))
			}
			return 0, fmt.Errorf("the step's pod failed: %s %s", pod.Status.Reason, pod.Status.Message)
		}
		poll := kubePoll
		for _, c := range pod.Status.Conditions {
			if !ended && c.Type == "PodScheduled" && c.Status == "False" && c.Reason == "Unschedulable" {
				wait.note(c.Message)
				if err := wait.tooLong(); err != nil {
					return 0, err
				}
				poll = kubeRoomPoll
			}
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(poll):
		}
	}
}

// The step's pod.
func (s *kubeSandbox) podSpec(spec sandboxSpec, errFile string) (map[string]any, error) {
	env := containerEnv(spec)
	if spec.Stdin != "" {
		env["STEP_STDIN"] = spec.Stdin
	}
	env["STEP_STDERR"] = errFile
	var envList []map[string]string
	for k, v := range env {
		envList = append(envList, map[string]string{"name": k, "value": v})
	}
	mounts, err := orderedMounts(spec)
	if err != nil {
		return nil, err
	}
	volumeNames := map[string]string{}
	var volumes []map[string]any
	var volumeMounts []map[string]any
	for _, m := range mounts {
		p, err := s.claimOf(m.Path)
		if err != nil {
			return nil, err
		}
		v, ok := volumeNames[p.claim]
		if !ok {
			v = fmt.Sprintf("claim-%d", len(volumeNames))
			volumeNames[p.claim] = v
			volumes = append(volumes, map[string]any{"name": v, "persistentVolumeClaim": map[string]any{"claimName": p.claim}})
		}
		volumeMounts = append(volumeMounts, map[string]any{"name": v, "mountPath": m.Path, "subPath": p.sub, "readOnly": m.ReadOnly})
	}
	volumes = append(volumes, map[string]any{"name": "tmp", "emptyDir": map[string]any{"medium": "Memory", "sizeLimit": "2Gi"}})
	volumeMounts = append(volumeMounts, map[string]any{"name": "tmp", "mountPath": "/tmp"})
	uid, gid, _ := strings.Cut(s.user, ":")
	b := make([]byte, 6)
	rand.Read(b)
	network := "webapp"
	if spec.Offline {
		network = "offline"
	}
	podSpec := map[string]any{
		"restartPolicy":                "Never",
		"automountServiceAccountToken": false,
		"enableServiceLinks":           false,
		"securityContext": map[string]any{
			"runAsUser": json.Number(uid), "runAsGroup": json.Number(gid), "runAsNonRoot": true,
			"seccompProfile": map[string]string{"type": "RuntimeDefault"},
		},
		"containers": []map[string]any{{
			"name":            "step",
			"image":           s.image,
			"imagePullPolicy": "IfNotPresent",
			"command":         containerCmd(spec, errFile),
			"env":             envList,
			"workingDir":      spec.Dir,
			"securityContext": map[string]any{
				"allowPrivilegeEscalation": false,
				"readOnlyRootFilesystem":   true,
				"capabilities":             map[string]any{"drop": []string{"ALL"}},
			},
			"resources": map[string]any{
				"limits":   map[string]string{"memory": fmt.Sprintf("%dMi", s.memoryMB), "cpu": fmt.Sprint(s.cpus)},
				"requests": map[string]string{"memory": "256Mi", "cpu": "100m"},
			},
			"volumeMounts": volumeMounts,
		}},
		"volumes": volumes,
	}
	if s.node != "" {
		// On the worker's node through the scheduler, by its name as a
		// DaemonSet's pods are, never by nodeName, which skips the
		// scheduler: the kubelet turns away a pod bound to a node without
		// room for it, where the scheduler holds it pending until the node
		// has room. It tolerates what the worker's pod does, and the node
		// being cordoned, as nodeName ignored that and the worker's steps go
		// on until the worker is drained; not a node under pressure, which it
		// waits out.
		podSpec["affinity"] = map[string]any{"nodeAffinity": map[string]any{
			"requiredDuringSchedulingIgnoredDuringExecution": map[string]any{"nodeSelectorTerms": []any{
				map[string]any{"matchFields": []any{map[string]any{"key": "metadata.name", "operator": "In", "values": []string{s.node}}}},
			}},
		}}
		podSpec["tolerations"] = append(slices.Clone(s.tolerations),
			json.RawMessage(`{"key":"node.kubernetes.io/unschedulable","operator":"Exists","effect":"NoSchedule"}`))
	}
	if s.runtime != "" {
		podSpec["runtimeClassName"] = s.runtime
	}
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata": map[string]any{
			"name":   "spoletta-step-" + hex.EncodeToString(b),
			"labels": map[string]string{sandboxLabel: "1", sandboxWorker: labelValue(s.self), sandboxNetwork: network},
		},
		"spec": podSpec,
	}, nil
}

// Calls the cluster's API, decoding its answer into out, if any.
func (s *kubeSandbox) call(ctx context.Context, method, path string, in, out any) error {
	resp, err := s.request(ctx, method, path, in)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// The service account's token is read for every request, as the kubelet
// rotates it.
func (s *kubeSandbox) request(ctx context.Context, method, path string, in any) (*http.Response, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.api+path, body)
	if err != nil {
		return nil, err
	}
	token, err := os.ReadFile(s.tokenFile)
	if err != nil {
		return nil, fmt.Errorf("the service account's token: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		var e struct {
			Message string `json:"message"`
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if json.Unmarshal(b, &e) != nil || e.Message == "" {
			e.Message = strings.TrimSpace(string(b))
		}
		return nil, apiError{resp.StatusCode, e.Message}
	}
	return resp, nil
}

// What the cluster's API answered a request it refused.
type apiError struct {
	code    int
	message string
}

func (e apiError) Error() string { return fmt.Sprintf("%d %s", e.code, e.message) }
