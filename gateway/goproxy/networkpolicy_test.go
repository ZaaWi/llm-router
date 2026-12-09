package main

import (
	"os"
	"testing"

	"gopkg.in/yaml.v3"
)

type networkPolicySelector struct {
	MatchLabels map[string]string `yaml:"matchLabels"`
}

type networkPolicyPeer struct {
	NamespaceSelector *networkPolicySelector `yaml:"namespaceSelector"`
	PodSelector       *networkPolicySelector `yaml:"podSelector"`
}

type networkPolicyIngress struct {
	From  []networkPolicyPeer `yaml:"from"`
	Ports []struct {
		Protocol string `yaml:"protocol"`
		Port     int    `yaml:"port"`
	} `yaml:"ports"`
}

type networkPolicyDocument struct {
	Spec struct {
		Ingress []networkPolicyIngress `yaml:"ingress"`
	} `yaml:"spec"`
}

func TestLiteLLMPoliciesPermitOnlyLabeledLabOpsOnAPIPort(t *testing.T) {
	paths := []string{
		"../litellm/05-networkpolicy.yaml",
		"../litellm/cloud-egress.yaml",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var policy networkPolicyDocument
			if err := yaml.Unmarshal(raw, &policy); err != nil {
				t.Fatal(err)
			}
			for _, ingress := range policy.Spec.Ingress {
				apiPort := false
				for _, port := range ingress.Ports {
					apiPort = apiPort || (port.Protocol == "TCP" && port.Port == 4000)
				}
				if !apiPort {
					continue
				}
				for _, peer := range ingress.From {
					if peer.NamespaceSelector != nil && peer.PodSelector != nil &&
						peer.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] == "labops" &&
						peer.PodSelector.MatchLabels["app.kubernetes.io/name"] == "labops" {
						return
					}
				}
			}
			t.Fatal("missing TCP/4000 ingress peer that ANDs the labops namespace and workload selectors")
		})
	}
}
