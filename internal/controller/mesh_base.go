package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

const (
	labelRouteType    = "klados.io/route-type"
	labelMeshProfile  = "klados.io/service-profile"
	routeTypeMeshBase = "gamma-mesh-base"
)

// MeshBaseRouteReconciler keeps a pass-through GAMMA HTTPRoute on every baseline Service that a ServiceProfile
// sets meshRouting for. A mesh such as Cilium starts to proxy a Service at its first route and stops at its last,
// and cuts the open connections both times. With a route that stays, previews come and go without that.
type MeshBaseRouteReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// Reconcile creates, updates, and removes the pass-through routes of one ServiceProfile.
// Deleting the profile deletes them through their owner reference.
func (r *MeshBaseRouteReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	profile := &previewv1alpha1.ServiceProfile{}
	if err := r.Get(ctx, req.NamespacedName, profile); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !profile.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}

	labels := map[string]string{
		"app.kubernetes.io/managed-by": "klados",
		labelRouteType:                 routeTypeMeshBase,
		// A profile name can be longer than a label value, so the label holds the UID.
		labelMeshProfile: string(profile.UID),
	}
	keep := map[string]struct{}{}
	prune := true
	if profile.Spec.IsCloneable() {
		for _, w := range profile.Spec.Workloads {
			if !w.MeshRouting {
				continue
			}
			svcName := w.ServiceName
			if svcName == "" {
				svcName = w.TargetService
			}
			svc := &corev1.Service{}
			if err := r.Get(ctx, types.NamespacedName{Namespace: profile.Namespace, Name: svcName}, svc); err != nil {
				if apierrors.IsNotFound(err) {
					continue // The Service watch brings the profile back when it appears.
				}
				return ctrl.Result{}, err
			}
			ports, err := meshRoutePorts(svc, w.MeshPorts)
			if err != nil {
				// Previews report this to their authors. A typo must not remove a route that is in use.
				ctrl.LoggerFrom(ctx).Info("permanent mesh route not updated", "reason", err.Error())
				prune = false
				continue
			}
			for _, port := range ports {
				route := &gatewayv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{
					Namespace: profile.Namespace,
					Name:      safeRouteName(svcName, fmt.Sprintf("meshbase-p%d", port), profile.Name),
				}}
				if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, route, func() error {
					route.Labels = labels
					if want := meshRouteSpec(svcName, "", port, nil); !equality.Semantic.DeepDerivative(want, route.Spec) {
						route.Spec = want
					}
					return controllerutil.SetControllerReference(profile, route, r.Scheme, controllerutil.WithBlockOwnerDeletion(false))
				}); err != nil {
					return ctrl.Result{}, fmt.Errorf("permanent mesh route %s: %w", route.Name, err)
				}
				keep[route.Name] = struct{}{}
			}
		}
	}

	if !prune {
		return ctrl.Result{}, nil
	}
	routes := &gatewayv1.HTTPRouteList{}
	if err := r.List(ctx, routes, client.InNamespace(profile.Namespace), client.MatchingLabels(labels)); err != nil {
		return ctrl.Result{}, err
	}
	for i := range routes.Items {
		if _, ok := keep[routes.Items[i].Name]; ok {
			continue
		}
		if err := r.Delete(ctx, &routes.Items[i]); client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{}, nil
}

// SetupWithManager registers the reconciler for ServiceProfiles, their routes, and the Services they name.
func (r *MeshBaseRouteReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("mesh-base-route").
		For(&previewv1alpha1.ServiceProfile{}).
		Owns(&gatewayv1.HTTPRoute{}).
		Watches(&corev1.Service{}, handler.EnqueueRequestsFromMapFunc(r.mapServiceToProfiles)).
		Complete(r)
}

func (r *MeshBaseRouteReconciler) mapServiceToProfiles(ctx context.Context, obj client.Object) []reconcile.Request {
	profiles := &previewv1alpha1.ServiceProfileList{}
	if err := r.List(ctx, profiles, client.InNamespace(obj.GetNamespace())); err != nil {
		return nil
	}
	var reqs []reconcile.Request
	for _, p := range profiles.Items {
		for _, w := range p.Spec.Workloads {
			if w.MeshRouting && (w.ServiceName == obj.GetName() || (w.ServiceName == "" && w.TargetService == obj.GetName())) {
				reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&p)})
				break
			}
		}
	}
	return reqs
}
