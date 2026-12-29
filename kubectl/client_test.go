package kubectl

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-test/deep"
)

func TestApplyKustomizeSetsGitAllowProtocol(t *testing.T) {
	testCases := []struct {
		name string
		env  []string
	}{
		{name: "without apply options environment"},
		{name: "with apply options environment", env: []string{"WAYBILL_ENV=present"}},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			fakeKustomize := filepath.Join(dir, "kustomize")
			script := "#!/bin/sh\nenv > \"$2/env\"\nexit 1\n"
			if err := os.WriteFile(fakeKustomize, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}

			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("GIT_ALLOW_PROTOCOL", "file")
			t.Setenv("CONTROLLER_ENV", "present")

			c := &Client{}
			_, _, err := c.applyKustomize(context.Background(), dir, ApplyOptions{Environment: tc.env})
			if err == nil {
				t.Fatal("expected applyKustomize to fail")
			}

			got, err := os.ReadFile(filepath.Join(dir, "env"))
			if err != nil {
				t.Fatal(err)
			}
			env := parseEnvironment(string(got))

			if got := env["GIT_ALLOW_PROTOCOL"]; got != "https:ssh" {
				t.Errorf("GIT_ALLOW_PROTOCOL = %q, want %q", got, "https:ssh")
			}
			if got := env["CONTROLLER_ENV"]; got != "present" {
				t.Errorf("CONTROLLER_ENV = %q, want %q", got, "present")
			}
			if len(tc.env) > 0 {
				if got := env["WAYBILL_ENV"]; got != "present" {
					t.Errorf("WAYBILL_ENV = %q, want %q", got, "present")
				}
			}
		})
	}
}

func parseEnvironment(raw string) map[string]string {
	env := make(map[string]string)
	for _, line := range strings.Split(raw, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			env[key] = value
		}
	}
	return env
}

func TestFilterErrOutput(t *testing.T) {
	testCases := []struct {
		output   string
		filtered bool
	}{
		{
			output:   `Error from server (BadRequest): error when creating "secrets/test.yaml": Secret in version "v1" cannot be handled as a Secret: v1.Secret.ObjectMeta: v1.ObjectMeta.TypeMeta: Kind: Data: decode base64: illegal base64 data at input byte 4, error found in #10 byte of ...|:"invalid"},"kind":"|..., bigger context ...|{"apiVersion":"v1","data":{"something":"invalid"},"kind":"Secret","metadata":{"annotations":{"kube|...`,
			filtered: true,
		},
		{
			output:   `The request is invalid: patch: Invalid value: "map[data:map[something:invalid] metadata:map[annotations:map[kubectl.kubernetes.io/last-applied-configuration:{\"apiVersion\":\"v1\",\"data\":{\"something\":\"invalid\"},\"kind\":\"Secret\",\"metadata\":{\"annotations\":{},\"name\":\"test\",\"namespace\":\"sys-auth\"},\"type\":\"Opaque\"}\n]]]": error decoding from json: illegal base64 data at input byte 4`,
			filtered: true,
		},
		{
			output:   `The request is invalid: patch: Invalid value: "map[data:map[something:map[]] metadata:map[annotations:map[kubectl.kubernetes.io/last-applied-configuration:{\"apiVersion\":\"v1\",\"data\":{\"something\":{}},\"kind\":\"Secret\",\"metadata\":{\"annotations\":{},\"name\":\"test\",\"namespace\":\"sys-auth\"},\"type\":\"Opaque\"}\n]]]": cannot restore slice from map`,
			filtered: true,
		},
		{
			output:   `Error from server (BadRequest): error when creating "secrets/test.yaml": Secret in version "v1" cannot be handled as a Secret: v1.Secret.Data: base64Codec: invalid input, error found in #10 byte of ...|omething":{}},"kind"|..., bigger context ...|{"apiVersion":"v1","data":{"something":{}},"kind":"Secret","metadata":{"annotations":{"ku|...`,
			filtered: true,
		},
		{
			output: `namespace/sys-auth configured
rolebinding.rbac.authorization.k8s.io/vault-configmap-applier unchanged
Warning: kubectl apply should be used on resource created by either kubectl create --save-config or kubectl apply
configmap/vault-tls configured
clusterrole.rbac.authorization.k8s.io/system:metrics-server unchanged
secret/k8s-auth-conf unchanged
Error from server (BadRequest): error when creating "secrets/test.yaml": Secret in version "v1" cannot be handled as a Secret: v1.Secret.ObjectMeta: v1.ObjectMeta.TypeMeta: Kind: Data: decode base64: illegal base64 data at input byte 4, error found in #10 byte of ...|:"invalid"},"kind":"|..., bigger context ...|{"apiVersion":"v1","data":{"something":"invalid"},"kind":"Secret","metadata":{"annotations":{"kube|...
`,
			filtered: true,
		},
		{
			output: `namespace/sys-auth configured (server dry run)
rolebinding.rbac.authorization.k8s.io/vault-configmap-applier unchanged (server dry run)
Warning: kubectl apply should be used on resource created by either kubectl create --save-config or kubectl apply
configmap/vault-tls configured (server dry run)
clusterrole.rbac.authorization.k8s.io/system:metrics-server unchanged (server dry run)
secret/k8s-auth-conf unchanged (server dry run)
The request is invalid: patch: Invalid value: "map[data:map[something:invalid] metadata:map[annotations:map[kubectl.kubernetes.io/last-applied-configuration:{\"apiVersion\":\"v1\",\"data\":{\"something\":\"invalid\"},\"kind\":\"Secret\",\"metadata\":{\"annotations\":{},\"name\":\"test\",\"namespace\":\"sys-auth\"},\"type\":\"Opaque\"}\n]]]": error decoding from json: illegal base64 data at input byte 4
`,
			filtered: true,
		},
		{
			output:   `The Secret "test_" is invalid: metadata.name: Invalid value: "test_": a DNS-1123 subdomain must consist of lower case alphanumeric characters, '-' or '.', and must start and end with an alphanumeric character (e.g. 'example.com', regex used for validation is '[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*')`,
			filtered: true,
		},
		{
			output:   `The request is invalid: patch: Invalid value: "map[data:map[invalid:map[]] metadata:map[annotations:map[kubectl.kubernetes.io/last-applied-configuration:{\"apiVersion\":\"v1\",\"data\":{\"invalid\":{}},\"kind\":\"ConfigMap\",\"metadata\":{\"annotations\":{},\"name\":\"test\",\"namespace\":\"labs\"}}\n]]]": unrecognized type: string`,
			filtered: false,
		},
		{
			output: `namespace/sys-auth configured (server dry run)
rolebinding.rbac.authorization.k8s.io/vault-configmap-applier unchanged (server dry run)
Warning: kubectl apply should be used on resource created by either kubectl create --save-config or kubectl apply
configmap/vault-tls configured (server dry run)
clusterrole.rbac.authorization.k8s.io/system:metrics-server unchanged (server dry run)
secret/k8s-auth-conf unchanged (server dry run)
`,
			filtered: false,
		},
		{
			output: `namespace/sys-auth configured (server dry run)
rolebinding.rbac.authorization.k8s.io/vault-configmap-applier unchanged (server dry run)
Warning: kubectl apply should be used on resource created by either kubectl create --save-config or kubectl apply
configmap/vault-tls configured (server dry run)
clusterrole.rbac.authorization.k8s.io/system:metrics-server unchanged (server dry run)
secret/k8s-auth-conf unchanged (server dry run)
The request is invalid: patch: Invalid value: "map[data:map[invalid:map[]] metadata:map[annotations:map[kubectl.kubernetes.io/last-applied-configuration:{\"apiVersion\":\"v1\",\"data\":{\"invalid\":{}},\"kind\":\"ConfigMap\",\"metadata\":{\"annotations\":{},\"name\":\"test\",\"namespace\":\"labs\"}}\n]]]": unrecognized type: string
`,
			filtered: false,
		},
	}

	for _, tc := range testCases {
		var want string
		if tc.filtered {
			want = omitErrOutputMessage
		} else {
			want = tc.output
		}

		got := filterErrOutput(tc.output)

		if diff := deep.Equal(got, want); diff != nil {
			t.Error(diff)
		}
	}

	for _, term := range omitErrOutputTerms {
		want := omitErrOutputMessage
		got := filterErrOutput(term)

		if diff := deep.Equal(got, want); diff != nil {
			t.Error(diff)
		}
	}
}

func TestSecretsErrMessage(t *testing.T) {
	testCases := []struct {
		name    string
		secrets []byte
		want    string
	}{
		{
			name: "includes namespace-qualified names of all Secrets",
			secrets: []byte(`apiVersion: v1
kind: Secret
metadata:
  name: db-creds
  namespace: example-ns
data:
  password: c2VjcmV0
---
apiVersion: v1
kind: Secret
metadata:
  name: api-token
  namespace: example-ns
stringData:
  token: my-plaintext-token-value
`),
			want: "Error applying Secret(s) [example-ns/api-token, example-ns/db-creds]; kubectl output has been omitted as it may contain sensitive data.\n",
		},
		{
			name: "works for a Secret with no namespace",
			secrets: []byte(`apiVersion: v1
kind: Secret
metadata:
  name: bare-secret
data:
  key: dmFsdWU=
`),
			want: "Error applying Secret(s) [bare-secret]; kubectl output has been omitted as it may contain sensitive data.\n",
		},
		{
			name: "falls back to generic message when Secret YAML has no metadata.name",
			secrets: []byte(`apiVersion: v1
kind: Secret
metadata:
  namespace: example-ns
data:
  key: dmFsdWU=
`),
			want: omitErrOutputMessage,
		},
		{
			name:    "falls back to generic message when secrets cannot be parsed",
			secrets: []byte("this: is: not: valid: yaml:\n  - {["),
			want:    omitErrOutputMessage,
		},
		{
			name:    "falls back to generic message for empty input",
			secrets: []byte{},
			want:    omitErrOutputMessage,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := secretsErrMessage(tc.secrets)
			if diff := deep.Equal(got, tc.want); diff != nil {
				t.Error(diff)
			}
		})
	}
}

func TestApplyOptionsArgs(t *testing.T) {
	testCases := []struct {
		options ApplyOptions
		want    []string
	}{
		{
			options: ApplyOptions{
				Namespace:      "example",
				DryRunStrategy: "server",
				PruneWhitelist: []string{
					"core/v1/ConfigMap",
					"core/v1/Pod",
					"rbac.authorization.k8s.io/v1beta1/RoleBinding",
				},
				ServerSide: true,
			},
			want: []string{"-n", "example", "--dry-run=server",
				"--server-side",
				"--force-conflicts",
				"--prune", "--all",
				"--prune-allowlist=core/v1/ConfigMap",
				"--prune-allowlist=core/v1/Pod",
				"--prune-allowlist=rbac.authorization.k8s.io/v1beta1/RoleBinding",
			},
		},
		{
			options: ApplyOptions{
				Namespace:      "example",
				DryRunStrategy: "server",
				PruneWhitelist: []string{
					"core/v1/ConfigMap",
					"core/v1/Pod",
					"rbac.authorization.k8s.io/v1beta1/RoleBinding",
				},
			},
			want: []string{"-n", "example", "--dry-run=server",
				"--prune", "--all",
				"--prune-allowlist=core/v1/ConfigMap",
				"--prune-allowlist=core/v1/Pod",
				"--prune-allowlist=rbac.authorization.k8s.io/v1beta1/RoleBinding",
			},
		},
		{
			options: ApplyOptions{
				Namespace: "example",
				PruneWhitelist: []string{
					"core/v1/ConfigMap",
					"core/v1/Pod",
					"rbac.authorization.k8s.io/v1beta1/RoleBinding",
				},
			},
			want: []string{"-n", "example",
				"--prune", "--all",
				"--prune-allowlist=core/v1/ConfigMap",
				"--prune-allowlist=core/v1/Pod",
				"--prune-allowlist=rbac.authorization.k8s.io/v1beta1/RoleBinding",
			},
		},
		{
			options: ApplyOptions{
				Namespace:      "example",
				DryRunStrategy: "server",
			},
			want: []string{"-n", "example", "--dry-run=server"},
		},
		{
			options: ApplyOptions{
				PruneWhitelist: []string{
					"core/v1/ConfigMap",
					"core/v1/Pod",
					"rbac.authorization.k8s.io/v1beta1/RoleBinding",
				},
			},
			want: []string{"--prune", "--all",
				"--prune-allowlist=core/v1/ConfigMap",
				"--prune-allowlist=core/v1/Pod",
				"--prune-allowlist=rbac.authorization.k8s.io/v1beta1/RoleBinding",
			},
		},
	}

	for _, tc := range testCases {
		got := tc.options.Args()

		if diff := deep.Equal(got, tc.want); diff != nil {
			t.Error(diff)
		}
	}
}

func TestSplitSecrets(t *testing.T) {
	testCases := []struct {
		yamlData      []byte
		resourcesData []byte
		secretsData   []byte
	}{
		{
			yamlData: []byte(`apiVersion: v1
kind: Secret
metadata:
  name: example
  namespace: example-ns
stringData:
  some-key: some-value
  some-other-key: some-other-value
---
apiVersion: v1
kind: Namespace
metadata:
  labels:
    name: example-ns
    some-label: some-value
  name: example-ns
---
apiVersion: v1
kind: ServiceAccount
metadata:
  annotations:
    some-annotation: some-value
  name: example
---
apiVersion: v1
data:
  some-value: c2Vuc2l0aXZlCg==
kind: Secret
metadata:
  name: example-1
  namespace: example-ns
type: Opaque
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: example
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: admin
subjects:
- kind: ServiceAccount
  name: kube-applier
  namespace: example-ns
`),
			resourcesData: []byte(`apiVersion: v1
kind: Namespace
metadata:
  labels:
    name: example-ns
    some-label: some-value
  name: example-ns
---
apiVersion: v1
kind: ServiceAccount
metadata:
  annotations:
    some-annotation: some-value
  name: example
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: example
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: admin
subjects:
- kind: ServiceAccount
  name: kube-applier
  namespace: example-ns
`),
			secretsData: []byte(`apiVersion: v1
kind: Secret
metadata:
  name: example
  namespace: example-ns
stringData:
  some-key: some-value
  some-other-key: some-other-value
---
apiVersion: v1
data:
  some-value: c2Vuc2l0aXZlCg==
kind: Secret
metadata:
  name: example-1
  namespace: example-ns
type: Opaque
`),
		},
		{
			yamlData: []byte(`apiVersion: v1
kind: Namespace
metadata:
  labels:
    name: example-ns
    some-label: some-value
  name: example-ns
---
apiVersion: v1
kind: ServiceAccount
metadata:
  annotations:
    some-annotation: some-value
  name: example
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: example
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: admin
subjects:
- kind: ServiceAccount
  name: kube-applier
  namespace: example-ns
`),
			resourcesData: []byte(`apiVersion: v1
kind: Namespace
metadata:
  labels:
    name: example-ns
    some-label: some-value
  name: example-ns
---
apiVersion: v1
kind: ServiceAccount
metadata:
  annotations:
    some-annotation: some-value
  name: example
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: example
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: admin
subjects:
- kind: ServiceAccount
  name: kube-applier
  namespace: example-ns
`),
			secretsData: []byte{},
		},
		{
			yamlData: []byte(`apiVersion: v1
kind: Secret
metadata:
  name: example
  namespace: example-ns
stringData:
  some-key: some-value
  some-other-key: some-other-value
---
apiVersion: v1
data:
  some-value: c2Vuc2l0aXZlCg==
kind: Secret
metadata:
  name: example-1
  namespace: example-ns
type: Opaque
`),
			resourcesData: []byte{},
			secretsData: []byte(`apiVersion: v1
kind: Secret
metadata:
  name: example
  namespace: example-ns
stringData:
  some-key: some-value
  some-other-key: some-other-value
---
apiVersion: v1
data:
  some-value: c2Vuc2l0aXZlCg==
kind: Secret
metadata:
  name: example-1
  namespace: example-ns
type: Opaque
`),
		},
		{
			yamlData:      []byte{},
			resourcesData: []byte{},
			secretsData:   []byte{},
		},
	}

	for _, tc := range testCases {
		resources, secrets, err := splitSecrets(tc.yamlData)
		if err != nil {
			t.Error(err)
			continue
		}

		if diff := deep.Equal(string(resources), string(tc.resourcesData)); diff != nil {
			t.Error(diff)
		}

		if diff := deep.Equal(string(secrets), string(tc.secretsData)); diff != nil {
			t.Error(diff)
		}
	}
}
