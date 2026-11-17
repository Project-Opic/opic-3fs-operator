// Package v1alpha1 contains the API schema for the OPIC 3FS day-2 operator.
//
// API group storage.opic.io is intentionally independent from the
// threefs.aliyun.com group used by Aliyun's kvc-3fs-operator: this schema was
// designed from scratch for the OPIC deployment (Helm chart owns day-0/1,
// this operator owns day-2) and shares no code with that project.
//
// +kubebuilder:object:generate=true
// +groupName=storage.opic.io
package v1alpha1

import (
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/scheme"
)

var (
	// GroupVersion is the group and version used to register these objects.
	GroupVersion = schema.GroupVersion{Group: "storage.opic.io", Version: "v1alpha1"}

	// SchemeBuilder collects the functions that add these types to a scheme.
	SchemeBuilder = &scheme.Builder{GroupVersion: GroupVersion}

	// AddToScheme adds this group's types to a scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)
