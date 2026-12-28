// Package v1alpha1 contains the v1alpha1 API of the pvekit.dev group: VMNodePool,
// CloudInitConfig and HostConfig.
// +kubebuilder:object:generate=true
// +groupName=pvekit.dev
package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var (
	// GroupVersion is the group and version used to register these objects.
	GroupVersion = schema.GroupVersion{Group: "pvekit.dev", Version: "v1alpha1"}

	// SchemeBuilder adds the types of this group version to a scheme.
	SchemeBuilder = runtime.NewSchemeBuilder(addKnownTypes)

	// AddToScheme adds the types of this group version to a scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)

func addKnownTypes(scheme *runtime.Scheme) error {
	scheme.AddKnownTypes(GroupVersion,
		&CloudInitConfig{}, &CloudInitConfigList{},
		&VMNodePool{}, &VMNodePoolList{},
		&HostConfig{}, &HostConfigList{},
		&VMTemplate{}, &VMTemplateList{},
	)
	metav1.AddToGroupVersion(scheme, GroupVersion)
	return nil
}
