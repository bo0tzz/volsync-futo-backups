//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/client-go/transport/spdy"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/bo0tzz/volsync-futo-backups/internal/futo"
)

// account is the mock OIDC subject the standalone is connected to.
const account = "e2e"

// forward forwards a local port to port of a ready pod matching selector, and returns its URL and a function
// that stops forwarding.
func forward(ctx context.Context, namespace, selector string, port int) (string, func(), error) {
	pod, err := readyPod(ctx, namespace, selector)
	if err != nil {
		return "", nil, err
	}

	transport, upgrader, err := spdy.RoundTripperFor(cfg)
	if err != nil {
		return "", nil, err
	}
	target := clientset.CoreV1().RESTClient().Post().Resource("pods").Namespace(namespace).Name(pod).SubResource("portforward").URL()
	dialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, target)
	stop, ready := make(chan struct{}), make(chan struct{})
	forwarder, err := portforward.New(dialer, []string{fmt.Sprintf("0:%d", port)}, stop, ready, io.Discard, io.Discard)
	if err != nil {
		return "", nil, err
	}
	failed := make(chan error, 1)
	go func() { failed <- forwarder.ForwardPorts() }()
	select {
	case <-ready:
	case err := <-failed:
		return "", nil, fmt.Errorf("forwarding to %s: %w", pod, err)
	case <-ctx.Done():
		close(stop)
		return "", nil, ctx.Err()
	}
	ports, err := forwarder.GetPorts()
	if err != nil {
		close(stop)
		return "", nil, err
	}
	return fmt.Sprintf("http://127.0.0.1:%d", ports[0].Local), func() { close(stop) }, nil
}

// readyPod returns the name of a ready pod matching selector.
func readyPod(ctx context.Context, namespace, selector string) (string, error) {
	pods, err := clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return "", err
	}
	for _, p := range pods.Items {
		if p.DeletionTimestamp == nil && podReady(&p) {
			return p.Name, nil
		}
	}
	return "", fmt.Errorf("no ready pod matches %s in %s", selector, namespace)
}

// execIn runs command in a ready pod matching selector.
func execIn(ctx context.Context, namespace, selector string, command ...string) error {
	pod, err := readyPod(ctx, namespace, selector)
	if err != nil {
		return err
	}
	req := clientset.CoreV1().RESTClient().Post().Resource("pods").Namespace(namespace).Name(pod).SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{Command: command, Stdout: true, Stderr: true}, scheme.ParameterCodec)
	executor, err := remotecommand.NewSPDYExecutor(cfg, http.MethodPost, req.URL())
	if err != nil {
		return err
	}
	var out bytes.Buffer
	if err := executor.StreamWithContext(ctx, remotecommand.StreamOptions{Stdout: &out, Stderr: &out}); err != nil {
		return fmt.Errorf("%v in %s: %w: %s", command, pod, err, out.String())
	}
	return nil
}

func podReady(pod *corev1.Pod) bool {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// standalone is a client for the standalone's API with the operator's API key, through a port forward.
type standalone struct {
	*futo.Client
	close func()
}

func openStandalone(ctx context.Context) (*standalone, error) {
	base, stop, err := forward(ctx, operatorNamespace, "app=standalone", 22676)
	if err != nil {
		return nil, err
	}
	key, err := apiKey(ctx)
	if err != nil {
		stop()
		return nil, err
	}
	c := &futo.Client{BaseURL: base, APIKey: key, HTTP: &http.Client{Timeout: 30 * time.Second}}
	return &standalone{Client: c, close: stop}, nil
}

func apiKey(ctx context.Context) (string, error) {
	var secret corev1.Secret
	err := k8s.Get(ctx, client.ObjectKey{Namespace: operatorNamespace, Name: apiKeySecret}, &secret)
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	return string(secret.Data["api-key"]), err
}

// connect connects the standalone to the e2e account if it isn't, and gives the operator a working API key.
func connect(ctx context.Context) error {
	api, err := openStandalone(ctx)
	if err != nil {
		return err
	}
	defer api.close()
	// Until it's connected, the standalone requires no authentication, and takes any API key.
	connected, err := api.RequiresAuthentication(ctx)
	if err != nil {
		return err
	}
	if connected && api.APIKey != "" {
		if _, err := api.ListEndpoints(ctx); err == nil {
			return nil
		}
	}
	flow := "/api/futo-backups/auth/oidc/device"
	if connected {
		flow = "/api/futo-backups/auth/session/device"
	}
	session, err := deviceLogin(ctx, api.BaseURL, flow)
	if err != nil {
		return err
	}
	var created struct{ Secret string }
	if err := call(ctx, http.MethodPost, api.BaseURL+"/api/futo-backups/api-key", sessionHeader(session), map[string]string{"name": "e2e"}, &created); err != nil {
		return fmt.Errorf("creating an API key: %w", err)
	}
	if created.Secret == "" {
		return errors.New("the standalone returned no API key")
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: operatorNamespace, Name: apiKeySecret}}
	data := map[string][]byte{"api-key": []byte(created.Secret)}
	if err := k8s.Get(ctx, client.ObjectKeyFromObject(secret), secret); apierrors.IsNotFound(err) {
		secret.Data = data
		return k8s.Create(ctx, secret)
	} else if err != nil {
		return err
	}
	secret.Data = data
	return k8s.Update(ctx, secret)
}

// deviceLogin runs one of the standalone's device logins and approves it at the mock OIDC provider as account,
// and returns the session token it ends with.
func deviceLogin(ctx context.Context, api, flow string) (string, error) {
	var start struct{ DeviceCode, UserCode string }
	if err := call(ctx, http.MethodPost, api+flow+"/authorize", nil, nil, &start); err != nil {
		return "", fmt.Errorf("starting the device login: %w", err)
	}
	oidc, stop, err := forward(ctx, "futo", "app=mock-oidc", 8092)
	if err != nil {
		return "", err
	}
	defer stop()
	approve := oidc + "/api/form/device?" + url.Values{"user_code": {start.UserCode}, "sub": {account}}.Encode()
	if err := call(ctx, http.MethodGet, approve, nil, nil, nil); err != nil {
		return "", fmt.Errorf("approving the device login: %w", err)
	}
	for {
		var poll struct{ Status, AccessToken, Reason string }
		if err := call(ctx, http.MethodPost, api+flow+"/token", nil, map[string]string{"deviceCode": start.DeviceCode}, &poll); err != nil {
			return "", fmt.Errorf("polling the device login: %w", err)
		}
		switch poll.Status {
		case "SUCCESS":
			if poll.AccessToken == "" {
				return "", errors.New("the device login gave no session token")
			}
			return poll.AccessToken, nil
		case "PENDING", "SLOW_DOWN":
		default:
			return "", fmt.Errorf("device login: %s %s", poll.Status, poll.Reason)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// sessionHeader authenticates a request with a session token.
func sessionHeader(token string) http.Header {
	return http.Header{"Cookie": {(&http.Cookie{Name: "sdk-session", Value: token}).String()}}
}

// apiKeyHeader authenticates a request with an API key.
func apiKeyHeader(key string) http.Header {
	return http.Header{"Authorization": {"Bearer " + key}}
}

// call sends body as JSON with header and decodes the response into out.
func call(ctx context.Context, method, target string, header http.Header, body, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: %s: %s", method, req.URL.Path, resp.Status, data)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

// operatorReady waits until the operator's pod is ready and is the only one.
func operatorReady(ctx context.Context) error {
	return wait(ctx, 3*time.Minute, func() error {
		return deploymentReady(ctx, operatorNamespace, operatorName)
	})
}

func deploymentReady(ctx context.Context, namespace, name string) error {
	var d appsv1.Deployment
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, &d); err != nil {
		return err
	}
	want := int32(1)
	if d.Spec.Replicas != nil {
		want = *d.Spec.Replicas
	}
	s := d.Status
	if s.ObservedGeneration != d.Generation || s.UpdatedReplicas != want || s.ReadyReplicas != want || s.Replicas != want {
		return fmt.Errorf("deployment %s/%s: %d of %d ready, %d updated, %d in all", namespace, name, s.ReadyReplicas, want, s.UpdatedReplicas, s.Replicas)
	}
	return nil
}

// wait polls check until it succeeds or timeout passes, and returns its last error then.
func wait(ctx context.Context, timeout time.Duration, check func() error) error {
	deadline := time.Now().Add(timeout)
	for {
		err := check()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: %w", ctx.Err(), err)
		case <-time.After(time.Second):
		}
	}
}
