package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"strconv"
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
	"github.com/eilst/borelace/internal/agent"
	"github.com/eilst/borelace/internal/tunnel"
)

var version = "dev"

func main() {
	if len(os.Args) == 2 && os.Args[1] == "version" {
		fmt.Println(version)
		return
	}
	if len(os.Args) < 2 || os.Args[1] != "http" {
		fmt.Fprintln(os.Stderr, "Usage: borelace http [flags] PORT | borelace version")
		if len(os.Args) == 2 && os.Args[1] == "--help" {
			return
		}
		os.Exit(2)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[2:]); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("borelace http", flag.ContinueOnError)
	ns := fs.String("namespace", "borelace", "operator namespace")
	name := fs.String("name", "http", "short DNS label prefix")
	path := fs.String("path", "/", "exact HTTP path to expose")
	lifetime := fs.Duration("ttl", time.Hour, "lifetime (30s to 24h)")
	public := fs.Bool("public", false, "accept callers without a token if the operator allows it")
	tokenFile := fs.String("token-file", "", "create caller token here instead of a temporary file")
	forward := fs.Int("relay-port", 0, "use a trusted local kubectl port-forward instead of public DNS")
	contextName := fs.String("context", "", "kubeconfig context")
	if err := fs.Parse(args); err != nil {
		return err
	}
	port, err := strconv.Atoi(fs.Arg(0))
	if err != nil || port < 1 || port > 65535 || fs.NArg() != 1 || *forward < 0 || *forward > 65535 {
		return errors.New("supply flags followed by a port between 1 and 65535")
	}
	if !tunnel.ValidName(*name) || len(*name) > 34 || !tunnel.ValidName(*ns) || !tunnel.ValidPath(*path) {
		return errors.New("invalid namespace, name or exact path")
	}
	if *lifetime < 30*time.Second || *lifetime > 24*time.Hour || *lifetime%time.Second != 0 {
		return errors.New("ttl must be 30s to 24h in whole seconds")
	}
	if *public && *tokenFile != "" {
		return errors.New("--public and --token-file are mutually exclusive")
	}
	k, err := kubeClient(*contextName)
	if err != nil {
		return err
	}
	secret := tunnel.Token()
	spec := api.TunnelSpec{TTLSeconds: int32(*lifetime / time.Second), ClientHash: tunnel.Hash(secret), Path: *path, Public: *public}
	if !*public {
		access := tunnel.Token()
		file, err := writeToken(*tokenFile, access)
		if err != nil {
			return err
		}
		defer os.Remove(file)
		fmt.Fprintln(os.Stderr, "Caller token file:", file)
		spec.AccessHash = tunnel.Hash(access)
	}
	t := api.Tunnel{ObjectMeta: metav1.ObjectMeta{GenerateName: *name + "-"}, Spec: spec}
	var created api.Tunnel
	if err := k.Post().Namespace(*ns).Resource("tunnels").Body(&t).Do(ctx).Into(&created); err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		pre := metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &created.UID}}
		if err := k.Delete().Namespace(*ns).Resource("tunnels").Name(created.Name).Body(&pre).Do(cleanup).Error(); err != nil && !apierrors.IsNotFound(err) {
			fmt.Fprintln(os.Stderr, "Could not confirm deletion. Check tunnel", created.Name)
		}
	}()
	u, err := waitURL(ctx, k, &created)
	if err != nil {
		return err
	}
	a := agent.Agent{Port: port, Path: *path, Token: secret, Host: u.Host, ForwardPort: *forward}
	ctx, stop := context.WithTimeout(ctx, *lifetime)
	defer stop()
	delay := time.Second
	for ctx.Err() == nil {
		err = a.Serve(ctx, func() { fmt.Println(u.String()); delay = time.Second })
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
		if err := k.Get().Namespace(*ns).Resource("tunnels").Name(created.Name).Do(ctx).Into(&current); err != nil {
			if apierrors.IsNotFound(err) {
				return nil
			}
			return err
		}
		if current.UID != created.UID || current.Status.Phase != "Ready" {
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
