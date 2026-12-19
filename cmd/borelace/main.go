package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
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
	fs.StringVar(&o.namespace, "namespace", "borelace", "operator namespace")
	fs.StringVar(&o.name, "name", "http", "short DNS label prefix")
	fs.StringVar(&o.path, "path", "/", "exact HTTP path to expose")
	fs.DurationVar(&o.ttl, "ttl", time.Hour, "lifetime (30s to 24h)")
	fs.BoolVar(&o.public, "public", false, "accept callers without a token if the operator allows it")
	fs.StringVar(&o.tokenFile, "token-file", "", "create caller token here instead of a temporary file")
	fs.IntVar(&o.relayPort, "relay-port", 0, "use a trusted local kubectl port-forward instead of public DNS")
	fs.StringVar(&o.context, "context", "", "kubeconfig context")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("supply flags followed by one PORT or HOST:PORT")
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
	opts      options
	kube      *rest.RESTClient
	created   api.Tunnel
	url       *url.URL
	secret    string
	tokenFile string
}

// open creates a lease and waits for its URL. The caller must close the result.
func open(ctx context.Context, o options, tokenWritten func(string)) (*lease, error) {
	if err := o.validate(); err != nil {
		return nil, err
	}
	k, err := kubeClient(o.context)
	if err != nil {
		return nil, err
	}
	l := &lease{opts: o, kube: k, secret: tunnel.Token()}
	spec := api.TunnelSpec{TTLSeconds: int32(o.ttl / time.Second), ClientHash: tunnel.Hash(l.secret), Path: o.path, Public: o.public}
	if !o.public {
		access := tunnel.Token()
		if l.tokenFile, err = writeToken(o.tokenFile, access); err != nil {
			return nil, err
		}
		tokenWritten(l.tokenFile)
		spec.AccessHash = tunnel.Hash(access)
	}
	t := api.Tunnel{ObjectMeta: metav1.ObjectMeta{GenerateName: o.name + "-"}, Spec: spec}
	if err := k.Post().Namespace(o.namespace).Resource("tunnels").Body(&t).Do(ctx).Into(&l.created); err != nil {
		l.close()
		return nil, err
	}
	if l.url, err = waitURL(ctx, k, &l.created); err != nil {
		l.close()
		return nil, err
	}
	return l, nil
}

func (l *lease) expires() time.Time { return l.created.CreationTimestamp.Add(l.opts.ttl) }

func (l *lease) close() {
	if l.tokenFile != "" {
		os.Remove(l.tokenFile)
	}
	if l.created.UID == "" {
		return
	}
	cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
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
	delay := time.Second
	for ctx.Err() == nil {
		err := c.Serve(ctx, func() { ready(); delay = time.Second })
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
