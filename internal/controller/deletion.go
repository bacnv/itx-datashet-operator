package controller

import (
	"context"

	ctrl "sigs.k8s.io/controller-runtime"

	v1alpha1 "github.com/itxom/itxom-dataset-operator/api/v1alpha1"
)

// reconcileDelete is implemented in Task 8.
func (r *DatasetReconciler) reconcileDelete(ctx context.Context, ds *v1alpha1.Dataset) (ctrl.Result, error) {
	return ctrl.Result{}, nil
}
