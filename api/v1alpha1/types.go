// Package v1alpha1 defines the namespaced Borelace API.
package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var GroupVersion = schema.GroupVersion{Group: "borelace.io", Version: "v1alpha1"}

type TunnelSpec struct {
	TTLSeconds int32  `json:"ttlSeconds"`
	ClientHash string `json:"clientHash"`
	AccessHash string `json:"accessHash,omitempty"`
	Public     bool   `json:"public"`
	Path       string `json:"path"`
}

type TunnelStatus struct {
	Phase     string       `json:"phase,omitempty"`
	URL       string       `json:"url,omitempty"`
	ExpiresAt *metav1.Time `json:"expiresAt,omitempty"`
	Reason    string       `json:"reason,omitempty"`
}

type Tunnel struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              TunnelSpec   `json:"spec"`
	Status            TunnelStatus `json:"status,omitempty"`
}

type TunnelList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Tunnel `json:"items"`
}

func AddToScheme(s *runtime.Scheme) {
	s.AddKnownTypes(GroupVersion, &Tunnel{}, &TunnelList{})
	metav1.AddToGroupVersion(s, GroupVersion)
}

func (t *Tunnel) DeepCopyObject() runtime.Object {
	if t == nil {
		return nil
	}
	out := *t
	t.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	out.Status.ExpiresAt = t.Status.ExpiresAt.DeepCopy()
	return &out
}
func (l *TunnelList) DeepCopyObject() runtime.Object {
	if l == nil {
		return nil
	}
	out := *l
	l.ListMeta.DeepCopyInto(&out.ListMeta)
	out.Items = make([]Tunnel, len(l.Items))
	for i := range l.Items {
		out.Items[i] = *l.Items[i].DeepCopyObject().(*Tunnel)
	}
	return &out
}
