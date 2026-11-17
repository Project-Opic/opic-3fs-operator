package controller

import (
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	storagev1alpha1 "github.com/Project-Opic/opic-3fs-operator/api/v1alpha1"
)

const (
	conditionProbeSucceeded = "ProbeSucceeded"
	conditionNodesHealthy   = "NodesHealthy"
	conditionTargetsHealthy = "TargetsHealthy"

	conditionProgressing = "Progressing"
	conditionBlocked     = "Blocked"
	conditionComplete    = "Complete"
)

// secondsOrDefault converts a CRD seconds field into a duration.
func secondsOrDefault(seconds int32, fallback int32) time.Duration {
	if seconds <= 0 {
		seconds = fallback
	}
	return time.Duration(seconds) * time.Second
}

// imageFor returns the component image for a tag: <prefix>/3fs-<component>:<tag>.
func imageFor(prefix, component, tag string) string {
	return fmt.Sprintf("%s/3fs-%s:%s", prefix, component, tag)
}

// containerName resolves the container that runs the 3FS binary.
func containerName(comp storagev1alpha1.ComponentRef) string {
	if comp.Container != "" {
		return comp.Container
	}
	return comp.Name
}

// podImage returns the image of the named container, or "" when absent.
func podImage(pod *corev1.Pod, container string) string {
	return specImage(pod.Spec, container)
}

// specImage returns the image of the named container in a pod spec.
func specImage(spec corev1.PodSpec, container string) string {
	for _, c := range spec.Containers {
		if c.Name == container {
			return c.Image
		}
	}
	return ""
}

// podReady reports whether the pod is Running with a Ready condition.
func podReady(pod *corev1.Pod) bool {
	if pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning {
		return false
	}
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.PodReady {
			return cond.Status == corev1.ConditionTrue
		}
	}
	return false
}

// allPodsOnImage reports whether every pod runs image in container and is Ready.
// An empty pod list is not considered a success.
func allPodsOnImage(pods []corev1.Pod, container, image string) bool {
	if len(pods) == 0 {
		return false
	}
	for i := range pods {
		if podImage(&pods[i], container) != image || !podReady(&pods[i]) {
			return false
		}
	}
	return true
}

// setCondition writes one condition on a status slice.
func setCondition(conditions *[]metav1.Condition, generation int64, condType string, status metav1.ConditionStatus, reason, message string) {
	meta.SetStatusCondition(conditions, metav1.Condition{
		Type:               condType,
		Status:             status,
		ObservedGeneration: generation,
		Reason:             reason,
		Message:            message,
		LastTransitionTime: metav1.Now(),
	})
}
