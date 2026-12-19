package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	api "github.com/eilst/borelace/api/v1alpha1"
	"github.com/eilst/borelace/internal/client"
	"github.com/eilst/borelace/internal/tunnel"

	// The container image has no system certificate store.
	_ "golang.org/x/crypto/x509roots/fallback"
)

var version = "dev"

const usage = "Usage: borelace http [flags] PORT|HOST:PORT | borelace mcp [flags] PORT|HOST:PORT... | borelace version"

func main() {
	if len(os.Args) == 2 && os.Args[1] == "version" {
		fmt.Println(version)
		return
	}
	if len(os.Args) < 2 || os.Args[1] != "http" && os.Args[1] != "mcp" {
		fmt.Fprintln(os.Stderr, usage)
		if len(os.Args) == 2 && os.Args[1] == "--help" {
			return
		}
		os.Exit(2)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	serve := run
	if os.Args[1] == "mcp" {
		serve = func(ctx context.Context, args []string) error { return mcp(ctx, args, os.Stdin, os.Stdout) }
	}
	if err := serve(ctx, os.Args[2:]); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type options struct {
	namespace, name, path, target, tokenFile, context string
	ttl                                               time.Duration
	public                                            bool
	relayPort                                         int
	// A join token and the relay's DNS suffix replace Kubernetes credentials.
	relay, joinToken, joinTokenFile string
}

// connection registers the flags that say how to reach the cluster or the relay.
func (o *options) connection(fs *flag.FlagSet) {
	fs.StringVar(&o.namespace, "namespace", "borelace", "operator namespace")
	fs.StringVar(&o.context, "context", "", "kubeconfig context")
	fs.IntVar(&o.relayPort, "relay-port", 0, "use a trusted local kubectl port-forward instead of public DNS")
	fs.StringVar(&o.relay, "relay", os.Getenv("BORELACE_RELAY"), "relay DNS suffix for joining with a token instead of kubeconfig")
	fs.StringVar(&o.joinTokenFile, "join-token-file", "", "file holding the join token. BORELACE_JOIN_TOKEN is read otherwise")
}

// join loads the join token, if any, and checks it against the relay setting.
func (o *options) join() error {
	o.joinToken = os.Getenv("BORELACE_JOIN_TOKEN")
	if o.joinTokenFile != "" {
		data, err := os.ReadFile(o.joinTokenFile)
		if err != nil {
			return err
		}
		o.joinToken = strings.TrimSpace(string(data))
	}
	if o.relay == "" && o.joinToken == "" {
		return nil
	}
	if !tunnel.ValidDomain(o.relay) || len(o.joinToken) < 32 {
		return errors.New("joining needs --relay with the relay DNS suffix and a join token of at least 32 characters")
	}
	return nil
}

func (o *options) validate() error {
	target, ok := tunnel.Target(o.target)
	if !ok || o.relayPort < 0 || o.relayPort > 65535 {
		return errors.New("supply flags followed by PORT or HOST:PORT with a port between 1 and 65535")
	}
	o.target = target
	if !tunnel.ValidName(o.name) || len(o.name) > 34 || !tunnel.ValidName(o.namespace) || !tunnel.ValidPath(o.path) {
		return errors.New("invalid namespace, name or exact path")
	}
	if o.ttl < 30*time.Second || o.ttl > 24*time.Hour || o.ttl%time.Second != 0 {
		return errors.New("ttl must be 30s to 24h in whole seconds")
	}
	if o.public && o.tokenFile != "" {
		return errors.New("--public and --token-file are mutually exclusive")
	}
	return nil
}

func run(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("borelace http", flag.ContinueOnError)
	var o options
	o.connection(fs)
	fs.StringVar(&o.name, "name", "http", "short DNS label prefix")
	fs.StringVar(&o.path, "path", "/", "exact HTTP path to expose")
	fs.DurationVar(&o.ttl, "ttl", time.Hour, "lifetime (30s to 24h)")
	fs.BoolVar(&o.public, "public", false, "accept callers without a token if the operator allows it")
	fs.StringVar(&o.tokenFile, "token-file", "", "create caller token here instead of a temporary file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("supply flags followed by one PORT or HOST:PORT")
	}
	if err := o.join(); err != nil {
		return err
	}
	o.target = fs.Arg(0)
	l, err := open(ctx, o, func(file string) { fmt.Fprintln(os.Stderr, "Caller token file:", file) })
	if err != nil {
		return err
	}
	defer l.close()
	return l.serve(ctx, func() { fmt.Println(l.url.String()) })
}

// A lease is one Tunnel object and the credentials this process holds for it.
type lease struct {
	opts options
	// kube is nil when the lease was created with a join token.
	kube      *rest.RESTClient
	created   api.Tunnel
	url       *url.URL
	expiry    time.Time
	secret    string
	tokenFile string
}

// open creates a lease and waits for its URL. The caller must close the result.
func open(ctx context.Context, o options, tokenWritten func(string)) (*lease, error) {
	if err := o.validate(); err != nil {
		return nil, err
	}
	var err error
	l := &lease{opts: o, secret: tunnel.Token()}
	spec := api.TunnelSpec{TTLSeconds: int32(o.ttl / time.Second), ClientHash: tunnel.Hash(l.secret), Path: o.path, Public: o.public}
	if !o.public {
		access := tunnel.Token()
		if l.tokenFile, err = writeToken(o.tokenFile, access); err != nil {
			return nil, err
		}
		tokenWritten(l.tokenFile)
		spec.AccessHash = tunnel.Hash(access)
	}
	if o.joinToken != "" {
		err = l.joinRelay(ctx, spec)
	} else if l.kube, err = kubeClient(o.context); err == nil {
		t := api.Tunnel{ObjectMeta: metav1.ObjectMeta{GenerateName: o.name + "-"}, Spec: spec}
		if err = l.kube.Post().Namespace(o.namespace).Resource("tunnels").Body(&t).Do(ctx).Into(&l.created); err == nil {
			l.expiry = l.created.CreationTimestamp.Add(o.ttl)
			l.url, err = waitURL(ctx, l.kube, &l.created)
		}
	}
	if err != nil {
		l.close()
		return nil, err
	}
	return l, nil
}

// relayRequest addresses the relay by hostname, or through a local port-forward when one is set.
func (l *lease) relayRequest(ctx context.Context, method, host, path string, body io.Reader) (*http.Response, error) {
	address := "https://" + host + path
	if l.opts.relayPort != 0 {
		address = fmt.Sprintf("http://127.0.0.1:%d%s", l.opts.relayPort, path)
	}
	req, err := http.NewRequestWithContext(ctx, method, address, body)
	if err != nil {
		return nil, err
	}
	req.Host = host
	if method == "POST" {
		req.Header.Set("Authorization", "Bearer "+l.opts.joinToken)
		req.Header.Set("Content-Type", "application/json")
	} else {
		req.Header.Set(tunnel.AccessHeader, l.secret)
	}
	hc := http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return hc.Do(req)
}

// joinRelay asks the relay to create the Tunnel on behalf of a join token holder.
func (l *lease) joinRelay(ctx context.Context, spec api.TunnelSpec) error {
	o := l.opts
	data, _ := json.Marshal(tunnel.LeaseRequest{Name: o.name, Path: spec.Path, TTLSeconds: spec.TTLSeconds, Public: spec.Public, ClientHash: spec.ClientHash, AccessHash: spec.AccessHash})
	res, err := l.relayRequest(ctx, "POST", tunnel.JoinLabel+"."+o.relay, tunnel.JoinPath, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("join relay: %w", err)
	}
	defer res.Body.Close()
	var reply tunnel.LeaseReply
	err = json.NewDecoder(io.LimitReader(res.Body, 4<<10)).Decode(&reply)
	if res.StatusCode != http.StatusCreated {
		return fmt.Errorf("relay refused the lease: %s %s", res.Status, reply.Reason)
	}
	u, perr := url.Parse(reply.URL)
	host := reply.Name + "-" + tunnel.Hash(reply.UID)[:16] + "." + o.relay
	if err != nil || perr != nil || reply.UID == "" || !strings.HasPrefix(reply.Name, o.name+"-") || u.Scheme != "https" || u.User != nil || u.Host != host || u.EscapedPath() != spec.Path || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("invalid lease returned by relay")
	}
	l.created.Name, l.created.UID, l.url, l.expiry = reply.Name, types.UID(reply.UID), u, reply.ExpiresAt
	return nil
}

func (l *lease) close() {
	if l.tokenFile != "" {
		os.Remove(l.tokenFile)
	}
	if l.created.UID == "" {
		return
	}
	cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if l.kube == nil {
		// The attachment credential proves this process created the lease.
		res, err := l.relayRequest(cleanup, "DELETE", l.url.Host, tunnel.ConnectPath, nil)
		if err == nil {
			res.Body.Close()
		}
		if err != nil || res.StatusCode != http.StatusNoContent && res.StatusCode != http.StatusNotFound {
			fmt.Fprintln(os.Stderr, "Could not confirm deletion. The lease", l.created.Name, "expires on its own")
		}
		return
	}
	pre := metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &l.created.UID}}
	if err := l.kube.Delete().Namespace(l.created.Namespace).Resource("tunnels").Name(l.created.Name).Body(&pre).Do(cleanup).Error(); err != nil && !apierrors.IsNotFound(err) {
		fmt.Fprintln(os.Stderr, "Could not confirm deletion. Check tunnel", l.created.Name)
	}
}

// serve forwards requests until the lease ends, reconnecting while it stays valid.
func (l *lease) serve(ctx context.Context, ready func()) error {
	c := client.Client{Target: l.opts.target, Path: l.opts.path, Token: l.secret, Host: l.url.Host, ForwardPort: l.opts.relayPort}
	ctx, stop := context.WithTimeout(ctx, l.opts.ttl)
	defer stop()
	delay, gone := time.Second, 0
	for ctx.Err() == nil {
		err := c.Serve(ctx, func() { ready(); delay, gone = time.Second, 0 })
		if err == nil || ctx.Err() != nil {
			break
		}
		fmt.Fprintln(os.Stderr, "Connection lost or unavailable. Retrying in", delay)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
		delay = min(15*time.Second, 2*delay)
		if l.kube == nil {
			// A restarting relay briefly forgets routes, so one refusal is not proof.
			if !errors.Is(err, client.ErrGone) {
				gone = 0
			} else if gone++; gone >= 3 {
				return errors.New("lease revoked")
			}
			continue
		}
		var current api.Tunnel
		if err := l.kube.Get().Namespace(l.created.Namespace).Resource("tunnels").Name(l.created.Name).Do(ctx).Into(&current); err != nil {
			if apierrors.IsNotFound(err) {
				return nil
			}
			return err
		}
		if current.UID != l.created.UID || current.Status.Phase != "Ready" {
			return errors.New("lease revoked")
		}
	}
	return nil
}

func writeToken(name, value string) (string, error) {
	var f *os.File
	var err error
	if name == "" {
		f, err = os.CreateTemp("", "borelace-*")
	} else {
		f, err = os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	}
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(value + "\n")
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func kubeClient(contextName string) (*rest.RESTClient, error) {
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{CurrentContext: contextName}).ClientConfig()
	if err != nil {
		return nil, err
	}
	scheme := runtime.NewScheme()
	api.AddToScheme(scheme)
	cfg.GroupVersion = &api.GroupVersion
	cfg.APIPath = "/apis"
	cfg.Timeout = 10 * time.Second
	cfg.NegotiatedSerializer = serializer.NewCodecFactory(scheme).WithoutConversion()
	return rest.RESTClientFor(cfg)
}

func waitURL(ctx context.Context, k *rest.RESTClient, t *api.Tunnel) (*url.URL, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	for {
		var current api.Tunnel
		if err := k.Get().Namespace(t.Namespace).Resource("tunnels").Name(t.Name).Do(ctx).Into(&current); err != nil {
			return nil, err
		}
		if current.UID != t.UID {
			return nil, errors.New("tunnel was replaced")
		}
		switch current.Status.Phase {
		case "Rejected":
			return nil, fmt.Errorf("operator rejected tunnel: %s", current.Status.Reason)
		case "Ready":
			u, err := url.Parse(current.Status.URL)
			prefix := t.Name + "-" + tunnel.Hash(string(t.UID))[:16] + "."
			if err != nil || u.Scheme != "https" || u.User != nil || !strings.HasPrefix(u.Host, prefix) || !tunnel.ValidDomain(strings.TrimPrefix(u.Host, prefix)) || u.EscapedPath() != t.Spec.Path || u.RawQuery != "" || u.Fragment != "" {
				return nil, errors.New("invalid route returned by operator")
			}
			return u, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(400 * time.Millisecond):
		}
	}
}
