// Copyright ectobase contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	utilsenvtest "github.com/ironcore-dev/ironcore/utils/envtest"
	utilapiserver "github.com/ironcore-dev/ironcore/utils/envtest/apiserver"
	authenticationv1 "k8s.io/api/authentication/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	computev1alpha1 "github.com/ectobase/ectobase/api/compute/v1alpha1"
	networkingv1alpha1 "github.com/ectobase/ectobase/api/networking/v1alpha1"
	runtimev1alpha1 "github.com/ectobase/ectobase/api/runtime/v1alpha1"

	bridgev1alpha1 "github.com/ectobase/ectobase-provider-bridge/api/v1alpha1"
	"github.com/ectobase/ectobase-provider-bridge/internal/bridge"
)

const (
	chart  = "../../deploy/helm/ectobase-provider-bridge"
	golden = "../../deploy/helm/testdata/ectobase-provider-bridge.golden.yaml"
	// releaseNamespace is the golden file's.
	releaseNamespace = "ectobase-bridge-system"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(60 * time.Second); !cond(); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// startCentral runs central: a kube-apiserver and etcd with the chart's CRD,
// and core's aggregated apiserver, built from the core module that this one
// requires, whose directory it returns too.
func startCentral(t *testing.T) (cfg *rest.Config, c client.Client, coreDir string) {
	t.Helper()
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Fatal("KUBEBUILDER_ASSETS is not set: run the tests with make test")
	}
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/ectobase/ectobase").Output()
	must(t, err)
	coreDir = strings.TrimSpace(string(out))
	binary := filepath.Join(t.TempDir(), "ectobase-apiserver")
	if out, err := exec.Command("go", "build", "-o", binary, "github.com/ectobase/ectobase/cmd/ectobase-apiserver").CombinedOutput(); err != nil {
		t.Fatalf("building core's ectobase-apiserver: %v: %s", err, out)
	}

	env := &envtest.Environment{CRDDirectoryPaths: []string{filepath.Join(chart, "crds")}, ErrorIfCRDPathMissing: true}
	// Central admits a provider's facts from its registered identity, by name
	// and UID: kube-apiserver forwards the UID.
	env.ControlPlane.GetAPIServer().Configure().Set("requestheader-uid-headers", "X-Remote-Uid")
	ext := &utilsenvtest.EnvironmentExtensions{APIServiceDirectoryPaths: []string{filepath.Join(coreDir, "config", "apiservice")}, ErrorIfAPIServicePathIsMissing: true}
	cfg, err = utilsenvtest.StartWithExtensions(env, ext)
	must(t, err)
	t.Cleanup(func() {
		if err := utilsenvtest.StopWithExtensions(env, ext); err != nil {
			t.Errorf("stopping kube-apiserver: %v", err)
		}
	})
	local := ext.APIServiceInstallOptions
	server, err := utilapiserver.New(cfg, utilapiserver.Options{
		Command: []string{binary}, Args: utilapiserver.EmptyProcessArgs().Set("mode", "central"),
		ETCDServers: []string{env.ControlPlane.Etcd.URL.String()},
		Host:        local.LocalServingHost, Port: local.LocalServingPort, CertDir: local.LocalServingCertDir,
		Stdout: os.Stderr, Stderr: os.Stderr,
	})
	must(t, err)
	must(t, server.Start())
	t.Cleanup(func() {
		if err := server.Stop(); err != nil {
			t.Errorf("stopping ectobase-apiserver: %v", err)
		}
	})
	s := scheme()
	must(t, computev1alpha1.AddToScheme(s))
	must(t, runtimev1alpha1.AddToScheme(s))
	c, err = client.New(cfg, client.Options{Scheme: s})
	must(t, err)
	eventually(t, "central's APIs", func() bool {
		return c.List(t.Context(), &networkingv1alpha1.NetworkPluginList{}) == nil &&
			c.List(t.Context(), &runtimev1alpha1.NetworkAttachmentList{}) == nil && c.List(t.Context(), &computev1alpha1.MachineList{}) == nil
	})
	return cfg, c, coreDir
}

// apply creates the objects of a rendered manifest that want keeps.
func apply(t *testing.T, c client.Client, manifest string, want func(*unstructured.Unstructured) bool) {
	t.Helper()
	f, err := os.Open(manifest)
	must(t, err)
	defer func() { _ = f.Close() }()
	n := 0
	for d := utilyaml.NewYAMLOrJSONDecoder(f, 4096); ; {
		u := &unstructured.Unstructured{}
		if err := d.Decode(&u.Object); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("%s: %v", manifest, err)
		}
		if len(u.Object) > 0 && want(u) {
			must(t, c.Create(t.Context(), u))
			n++
		}
	}
	if n == 0 {
		t.Fatalf("%s has none of the objects", manifest)
	}
}

// as is cfg with a token of the ServiceAccount namespace/name.
func as(t *testing.T, cfg *rest.Config, c client.Client, namespace, name string) *rest.Config {
	t.Helper()
	tr := &authenticationv1.TokenRequest{}
	must(t, c.SubResource("token").Create(t.Context(), &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}}, tr))
	r := rest.AnonymousClientConfig(cfg)
	r.BearerToken = tr.Status.Token
	return r
}

// refusals counts the log records about a request that RBAC refused.
type refusals struct {
	slog.Handler
	n *atomic.Int32
}

func (r refusals) Handle(ctx context.Context, rec slog.Record) error {
	text := rec.Message
	rec.Attrs(func(a slog.Attr) bool { text += " " + a.Value.String(); return true })
	if strings.Contains(text, "forbidden") {
		r.n.Add(1)
	}
	return r.Handler.Handle(ctx, rec)
}
func (r refusals) WithAttrs(as []slog.Attr) slog.Handler {
	return refusals{r.Handler.WithAttrs(as), r.n}
}
func (r refusals) WithGroup(g string) slog.Handler { return refusals{r.Handler.WithGroup(g), r.n} }

// TestAgainstCentral runs both modes of the controller against an unchanged
// core, each as its ServiceAccount with the chart's RBAC (the golden file)
// and core's own ClusterRole and Lease policy (core's golden file): the
// registration, a grant from pending to Ready, the refused ones, a Fence and
// a release.
func TestAgainstCentral(t *testing.T) {
	cfg, c, coreDir := startCentral(t)
	ctx := t.Context()
	forbidden := refusals{slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}), new(atomic.Int32)}
	ctrl.SetLogger(logr.FromSlogHandler(forbidden))

	const tenant = "tenant-a"
	for _, ns := range []string{runtimev1alpha1.DefaultProviderLeaseNamespace, releaseNamespace, tenant} {
		must(t, c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}))
	}
	apply(t, c, filepath.Join(coreDir, "deploy/helm/testdata/ectobase-central.golden.yaml"), func(u *unstructured.Unstructured) bool {
		return u.GetLabels()["app.kubernetes.io/component"] == "providers"
	})
	apply(t, c, golden, func(u *unstructured.Unstructured) bool {
		k := u.GetKind()
		return k != "Deployment" && k != "DaemonSet" && k != "Job"
	})

	// The install hook, then an upgrade's: the registration keeps its UID.
	registrar := as(t, cfg, c, releaseNamespace, "ectobase-provider-bridge-register")
	const identity = "ectobase-provider-bridge-controller"
	must(t, runRegister(ctx, registrar, identity))
	plugin, sa := &networkingv1alpha1.NetworkPlugin{}, &corev1.ServiceAccount{}
	must(t, c.Get(ctx, client.ObjectKey{Name: bridge.Name}, plugin))
	must(t, c.Get(ctx, client.ObjectKey{Namespace: runtimev1alpha1.ProviderNamespace, Name: identity}, sa))
	if got := plugin.Spec.IdentityRef; got.Name != sa.Name || got.UID != sa.UID {
		t.Fatalf("registered %+v, want %s %s", got, sa.Name, sa.UID)
	}
	uid := plugin.UID
	// The ServiceAccount was created again, as by a reinstall.
	must(t, c.Delete(ctx, sa))
	sa = &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: runtimev1alpha1.ProviderNamespace, Name: identity}}
	must(t, c.Create(ctx, sa))
	for range 2 {
		must(t, runRegister(ctx, registrar, identity))
	}
	must(t, c.Get(ctx, client.ObjectKey{Name: bridge.Name}, plugin))
	if plugin.UID != uid || plugin.Spec.IdentityRef.UID != sa.UID {
		t.Fatalf("after the upgrade the registration is %s of %+v, want %s of %s", plugin.UID, plugin.Spec.IdentityRef, uid, sa.UID)
	}

	// The API's own rules.
	network := func(name, br string, mtu int32) *bridgev1alpha1.BridgeNetwork {
		return &bridgev1alpha1.BridgeNetwork{ObjectMeta: metav1.ObjectMeta{Namespace: tenant, Name: name}, Spec: bridgev1alpha1.BridgeNetworkSpec{Bridge: br, MTU: mtu}}
	}
	for _, bad := range []*bridgev1alpha1.BridgeNetwork{network("bad", "", 0), network("bad", "sixteen-letters1", 0), network("bad", "a/b", 0), network("bad", "br0", 100)} {
		if err := c.Create(ctx, bad); !apierrors.IsInvalid(err) {
			t.Errorf("creating %+v: %v, want Invalid", bad.Spec, err)
		}
	}
	lan := network("lan", "br0", 1400)
	must(t, c.Create(ctx, lan))
	must(t, c.Create(ctx, network("mgmt", "docker0", 0)))
	changed := lan.DeepCopy()
	changed.Spec.Bridge = "vmbr1"
	if err := c.Update(ctx, changed); !apierrors.IsInvalid(err) {
		t.Errorf("changing the bridge: %v, want Invalid", err)
	}

	controllerCfg := as(t, cfg, c, runtimev1alpha1.ProviderNamespace, identity)
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- run(runCtx, controllerCfg, options{allowed: "br0,vmbr1",
			leaderElectionNamespace: runtimev1alpha1.ProviderNamespace, providerLeaseNamespace: runtimev1alpha1.DefaultProviderLeaseNamespace})
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("the controller: %v", err)
		}
		if n := forbidden.n.Load(); n > 0 {
			t.Errorf("the controller's RBAC refused %d of its requests", n)
		}
	})

	// The class and the grants, as an operator and core make them.
	must(t, c.Create(ctx, &networkingv1alpha1.NetworkAttachmentClass{ObjectMeta: metav1.ObjectMeta{Name: "bridge"},
		Spec: networkingv1alpha1.NetworkAttachmentClassSpec{Plugin: bridge.Name, LiveMigration: true, HostFencing: networkingv1alpha1.HostFencingNotRequired}}))
	cell := &runtimev1alpha1.CellObjectReference{Name: "cell-a", UID: "cell-a-uid"}
	grant := func(machine, network string, cell *runtimev1alpha1.CellObjectReference) *runtimev1alpha1.NetworkAttachment {
		t.Helper()
		inst := &runtimev1alpha1.MachineInstance{ObjectMeta: metav1.ObjectMeta{Namespace: tenant, Name: machine + ".e1"},
			Spec: runtimev1alpha1.MachineInstanceSpec{MachineRef: runtimev1alpha1.MachineReference{Name: machine}, Epoch: 1,
				Role: runtimev1alpha1.RoleActive, Class: runtimev1alpha1.InstanceClass{Name: "small"}, CellRef: cell}}
		must(t, c.Create(ctx, inst))
		na := &runtimev1alpha1.NetworkAttachment{
			ObjectMeta: metav1.ObjectMeta{Namespace: tenant, Name: machine + ".e1.eth0", Labels: map[string]string{
				runtimev1alpha1.LabelProvider: bridge.Name, runtimev1alpha1.LabelMachine: machine,
				runtimev1alpha1.LabelMachineUID: "m-" + machine, runtimev1alpha1.LabelEpoch: "1"}},
			Spec: runtimev1alpha1.NetworkAttachmentSpec{ClassName: "bridge", InstanceName: inst.Name, InstanceUID: inst.UID, Interface: "eth0",
				Epoch: 1, Mode: runtimev1alpha1.GrantModeActive, CellRef: cell, LiveMigration: true, HostFencing: runtimev1alpha1.HostFencingNotRequired,
				PluginRef:  &runtimev1alpha1.NetworkPluginReference{Name: bridge.Name, UID: uid},
				BackendRef: &runtimev1alpha1.TypedObjectReference{APIGroup: bridgev1alpha1.Group, Kind: bridgev1alpha1.KindBridgeNetwork, Name: network}},
		}
		must(t, c.Create(ctx, na))
		return na
	}
	get := func(na *runtimev1alpha1.NetworkAttachment) bool {
		return c.Get(ctx, client.ObjectKeyFromObject(na), na) == nil
	}

	// Placeable: the cells with the bridge, and no live migration although
	// the class allows it.
	unplaced := grant("new", "lan", nil)
	eventually(t, "the unplaced grant's constraints", func() bool { return get(unplaced) && len(unplaced.Status.AllowedTopology) > 0 })
	if got := fmt.Sprint(unplaced.Status.AllowedTopology); !strings.Contains(got, "bridge.ectobase.dev/br0") || unplaced.Status.LiveMigration {
		t.Errorf("the constraints are %s, live migration %v", got, unplaced.Status.LiveMigration)
	}

	web := grant("web", "lan", cell)
	eventually(t, "the grant Ready", func() bool { return get(web) && web.Status.Phase == runtimev1alpha1.GrantPhaseReady })
	if got, err := bridge.DecodeContext(web.Status.Context); err != nil || got != (bridge.Context{Bridge: "br0", MTU: 1400, Network: string(lan.UID)}) {
		t.Errorf("the grant's context is %+v, %v", got, err)
	}

	denied := grant("bad", "mgmt", cell)
	eventually(t, "the grant of a bridge that is not allowed refused", func() bool {
		if !get(denied) {
			return false
		}
		r := meta.FindStatusCondition(denied.Status.Conditions, runtimev1alpha1.ConditionReady)
		return r != nil && r.Status == metav1.ConditionFalse && r.Reason == runtimev1alpha1.ReasonInvalid && strings.Contains(r.Message, "docker0")
	})
	if len(denied.Status.Context) != 0 {
		t.Errorf("the refused grant has the context %s", denied.Status.Context)
	}

	// The provider Lease, and what the plugin says of itself: no address
	// fencing.
	lease := &coordinationv1.Lease{}
	leaseKey := client.ObjectKey{Namespace: runtimev1alpha1.DefaultProviderLeaseNamespace, Name: runtimev1alpha1.ProviderLeaseName(bridge.Name)}
	eventually(t, "the provider Lease", func() bool { return c.Get(ctx, leaseKey, lease) == nil && lease.Spec.RenewTime != nil })
	eventually(t, "the plugin Ready", func() bool {
		return c.Get(ctx, client.ObjectKey{Name: bridge.Name}, plugin) == nil && meta.IsStatusConditionTrue(plugin.Status.Conditions, "Ready")
	})
	if len(plugin.Status.Capabilities) != 0 {
		t.Errorf("the plugin claims %v", plugin.Status.Capabilities)
	}

	// A lost host's Fence. Core asks a provider without address fencing for
	// the subject alone, and the entry says that the host was not cut off.
	fence := &runtimev1alpha1.Fence{
		ObjectMeta: metav1.ObjectMeta{Namespace: tenant, Name: "web.e1", Labels: map[string]string{
			runtimev1alpha1.LabelMachineUID: "m-web", runtimev1alpha1.LabelMachine: "web", runtimev1alpha1.LabelEpoch: "1"}},
		Spec: runtimev1alpha1.FenceSpec{MachineRef: runtimev1alpha1.MachineReference{Name: "web", UID: "m-web"}, Epoch: 1, Reason: runtimev1alpha1.FenceReasonHostLost,
			Network: &runtimev1alpha1.FenceNetwork{MachineUID: "m-web", UpToEpoch: 1, Interfaces: []string{"eth0"},
				Plugins: []runtimev1alpha1.FenceNetworkPlugin{{Plugin: bridge.Name, Interfaces: []string{"eth0"}}}},
			Enforcers: []string{bridge.Name}, HostAddresses: []string{"192.0.2.1"}},
	}
	must(t, c.Create(ctx, fence))
	eventually(t, "the Fence's entry", func() bool {
		return c.Get(ctx, client.ObjectKeyFromObject(fence), fence) == nil && runtimev1alpha1.EnforcerStatus(fence, bridge.Name) != nil
	})
	if e := runtimev1alpha1.EnforcerStatus(fence, bridge.Name); e.Phase != runtimev1alpha1.FenceEnforcerEnforced || !strings.Contains(e.Message, "the lost host was not cut off") {
		t.Errorf("the entry is %+v", e)
	}

	// A deleted grant is released.
	must(t, c.Delete(ctx, web))
	eventually(t, "the grant gone", func() bool { return apierrors.IsNotFound(c.Get(ctx, client.ObjectKeyFromObject(web), web)) })
}
