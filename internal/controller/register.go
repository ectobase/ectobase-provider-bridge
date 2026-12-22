// Copyright ectobase contributors
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	networkingv1alpha1 "github.com/ectobase/ectobase/api/networking/v1alpha1"
	runtimev1alpha1 "github.com/ectobase/ectobase/api/runtime/v1alpha1"

	"github.com/ectobase/ectobase-provider-bridge/internal/bridge"
)

// RegisterPlugin registers the ServiceAccount named serviceAccount, of
// central's providers' namespace, as the identity of the plugin's
// NetworkPlugin. It creates the NetworkPlugin or updates the one there, and
// never deletes it: its UID is the installation, which every grant names.
func RegisterPlugin(ctx context.Context, c client.Client, serviceAccount string) error {
	sa := &corev1.ServiceAccount{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: runtimev1alpha1.ProviderNamespace, Name: serviceAccount}, sa); err != nil {
		return fmt.Errorf("reading the provider's ServiceAccount: %w", err)
	}
	ref := networkingv1alpha1.ProviderIdentityReference{Name: sa.Name, UID: sa.UID}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		p := &networkingv1alpha1.NetworkPlugin{}
		err := c.Get(ctx, client.ObjectKey{Name: bridge.Name}, p)
		if apierrors.IsNotFound(err) {
			p = &networkingv1alpha1.NetworkPlugin{ObjectMeta: metav1.ObjectMeta{Name: bridge.Name},
				Spec: networkingv1alpha1.NetworkPluginSpec{IdentityRef: ref}}
			return c.Create(ctx, p)
		}
		if err != nil || p.Spec.IdentityRef == ref {
			return err
		}
		p.Spec.IdentityRef = ref
		return c.Update(ctx, p)
	})
}
