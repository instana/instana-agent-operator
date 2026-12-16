/*
 * (c) Copyright IBM Corp. 2024, 2025
 */

package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	log "k8s.io/klog/v2"

	v1 "github.com/instana/instana-agent-operator/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/e2e-framework/klient/k8s"
	"sigs.k8s.io/e2e-framework/klient/k8s/resources"
	"sigs.k8s.io/e2e-framework/klient/wait"
	"sigs.k8s.io/e2e-framework/klient/wait/conditions"
	"sigs.k8s.io/e2e-framework/pkg/env"
	"sigs.k8s.io/e2e-framework/pkg/envconf"
	e2etypes "sigs.k8s.io/e2e-framework/pkg/types"
	"sigs.k8s.io/e2e-framework/pkg/utils"
)

// This file exposes the reusable assets which are used during the e2e test

// env.Funcs to be used in the test initialization

// CollectOperatorLogsOnFailure collects operator logs when a test fails for easier debugging
// This is a common utility function used across multiple e2e tests
func CollectOperatorLogsOnFailure(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		if t.Failed() {
			t.Log("==== Test failed, collecting operator logs ====")
			p := utils.RunCommand(
				"kubectl logs -n instana-agent deployment/instana-agent-controller-manager --tail=100",
			)
			if p.Err() != nil {
				t.Logf("Could not collect operator logs: %v", p.Err())
			} else {
				t.Logf("Operator logs (last 100 lines):\n%s", p.Result())
			}
		}
	})
}

// DeleteAgentNamespace ensures a proper cleanup of existing instana agent installations.
// The namespace cannot be just deleted in all scenarios, as finalizers on the agent CR might block the namespace termination
func EnsureAgentNamespaceDeletion() env.Func {
	return func(ctx context.Context, cfg *envconf.Config) (context.Context, error) {
		log.Info("==== Startup Cleanup, errors are expected if resources are not available ====")
		log.Infof("Ensure namespace %s is not present", cfg.Namespace())
		// Create a client to interact with the Kube API
		r, err := resources.New(cfg.Client().RESTConfig())
		if err != nil {
			return ctx, fmt.Errorf("failed to initialize client: %v", err)
		}

		p := utils.RunCommand("kubectl get pods -n instana-agent")
		log.Info("Current pods: ", p.Command(), p.ExitCode(), "\n", p.Result())

		p = utils.RunCommand("kubectl get agent instana-agent -o yaml -n instana-agent")
		// redact agent key if present
		log.Info(
			"Current agent CR: ",
			p.Command(),
			p.ExitCode(),
			"\n",
			strings.ReplaceAll(p.Result(), InstanaTestCfg.InstanaBackend.AgentKey, "***"),
		)

		// Cleanup a potentially existing Agent CR first
		if _, err = DeleteAgentCRIfPresent()(ctx, cfg); err != nil {
			log.Info("Agent CR cleanup err: ", err)
		}

		log.Info("Agent CR cleanup completed")

		// Clean up ALL Agent CRs from ALL namespaces to prevent CRD deletion from getting stuck
		// This is critical because CRDs cannot be deleted while CRs with finalizers exist
		log.Info("Cleaning up all Agent CRs from all namespaces to prevent CRD deletion issues")
		cleanupAllAgentCRs()

		// full purge of resources if anything would be left in the cluster
		p = utils.RunCommand(
			"kubectl delete " +
				"-n " + InstanaNamespace + " " +
				"crd/agents.instana.io " +
				"clusterrole/instana-agent-k8sensor " +
				"clusterrole/instana-agent-clusterrole " +
				"clusterrolebinding/instana-agent-clusterrolebinding " +
				"role/leader-election-role " +
				"rolebinding/leader-election-rolebinding",
		)
		if p.Err() != nil {
			log.Warningf(
				"Could not remove some artifacts, ignoring as they might not be present %s - %s - %s - %d",
				p.Command(),
				p.Err(),
				p.Out(),
				p.ExitCode(),
			)
		}

		// Check if namespace exist, otherwise just skip over it
		agentNamespace := &corev1.Namespace{}
		err = r.Get(ctx, InstanaNamespace, InstanaNamespace, agentNamespace)
		if apierrors.IsNotFound(err) {
			log.Infof("Namespace %s was not found, skipping deletion", cfg.Namespace())
			return ctx, nil
		}

		// Something on the API request failed, this should fail the cleanup
		if err != nil {
			return ctx, fmt.Errorf("failed to get namespace: %v", err)
		}

		// Delete the Namespace
		log.Info("Deleting namespace and waiting for successful termination")
		if err = r.Delete(ctx, agentNamespace); err != nil {
			return ctx, fmt.Errorf("namespace deletion failed: %v", err)
		}

		// Wait for the termination of the namespace
		namespaceList := &corev1.NamespaceList{
			Items: []corev1.Namespace{
				*agentNamespace,
			},
		}

		err = wait.For(conditions.New(r).ResourcesDeleted(namespaceList))
		if err != nil {
			return ctx, fmt.Errorf("error while waiting for namespace deletion: %v", err)
		}
		log.Infof("Namespace %s is gone", cfg.Namespace())
		log.Info("==== Cleanup completed ====")
		return ctx, nil
	}
}

func DeleteAgentCRIfPresent() env.Func {
	return func(ctx context.Context, cfg *envconf.Config) (context.Context, error) {
		log.Info("Ensure agent CR is not present")
		// Create a client to interact with the Kube API
		r, err := resources.New(cfg.Client().RESTConfig())
		if err != nil {
			return ctx, fmt.Errorf("cleanup: Error initializing client to delete agent CR: %v", err)
		}

		// Assume an existing namespace at this point, check if an agent CR is present (requires to adjust schema of current client)
		r.WithNamespace(InstanaNamespace)
		err = v1.AddToScheme(r.GetScheme())
		if err != nil {
			// If this fails, the cleanup will not work properly -> failing
			return ctx, fmt.Errorf(
				"cleanup: Error could not add agent types to current scheme: %v",
				err,
			)
		}

		// If the agent cr is available, but the operator is already gone, the finalizer will never be removed
		// This will lead to a delayed namespace termination which never completes. To avoid that, patch the agent CR
		// to remove the finalizer. Afterwards, it can be successfully deleted.
		agent := &v1.InstanaAgent{}
		err = r.Get(ctx, AgentCustomResourceName, InstanaNamespace, agent)
		if apierrors.IsNotFound(err) {
			// No agent cr found, skip this cleanup step
			log.Info("No agent CR present, skipping deletion")
			return ctx, nil
		}

		// The agent CR could not be fetched due to a different reason, failing
		if err != nil {
			return ctx, fmt.Errorf("cleanup: Fetch agent CR failed: %v", err)
		}

		// Removing the finalizer from the existing Agent CR to make it deletable
		// kubectl patch agent instana-agent -p '{"metadata":{"finalizers":[]}}' --type=merge
		log.Info("Patching agent cr to remove finalizers")
		err = r.Patch(ctx, agent, k8s.Patch{
			PatchType: types.MergePatchType,
			Data:      []byte(`{"metadata":{"finalizers":[]}}`),
		})
		if err != nil {
			return ctx, fmt.Errorf("cleanup: Patch agent CR failed: %v", err)
		}

		log.Info("Deleting CR")
		// delete explicitly, namespace deletion would delete the agent CR as well if the finalizer is not present
		err = r.Delete(ctx, agent)

		if err != nil {
			// The deletion failed for some reason, failing the cleanup
			return ctx, fmt.Errorf("cleanup: Delete agent CR failed: %v", err)
		}

		agentCrList := &v1.InstanaAgentList{
			Items: []v1.InstanaAgent{*agent},
		}

		// Ensure to wait for the agent CR to disappear before continuing
		err = wait.For(conditions.New(r).ResourcesDeleted(agentCrList))
		if err != nil {
			return ctx, fmt.Errorf("cleanup: Waiting for agent CR deletion failed: %v", err)
		}
		log.Info("Agent CR is gone")
		return ctx, nil
	}
}

// cleanupAllAgentCRs removes all Agent CRs from all namespaces to prevent CRD deletion from getting stuck.
// This is critical because CRDs cannot be deleted while CRs with finalizers exist in any namespace.
func cleanupAllAgentCRs() {
	log.Info("Searching for Agent CRs in all namespaces")

	// Get all Agent CRs across all namespaces
	p := utils.RunCommand(
		"kubectl get agents.instana.io -A --no-headers -o custom-columns=NAMESPACE:.metadata.namespace,NAME:.metadata.name",
	)
	if p.Err() != nil {
		log.Warningf("Could not list Agent CRs across namespaces: %v", p.Err())
		return
	}

	output := strings.TrimSpace(p.Result())
	if output == "" {
		log.Info("No Agent CRs found in any namespace")
		return
	}

	// Parse and delete each Agent CR
	lines := strings.Split(output, "\n")
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		namespace := fields[0]
		name := fields[1]

		log.Infof("Found Agent CR %s/%s, removing finalizers and deleting", namespace, name)

		// Remove finalizers first to allow deletion
		patchCmd := fmt.Sprintf(
			"kubectl patch agent %s -n %s -p '{\"metadata\":{\"finalizers\":[]}}' --type=merge 2>&1",
			name,
			namespace,
		)
		patchResult := utils.RunCommand(patchCmd)
		if patchResult.Err() != nil {
			// Check if error is because CRD doesn't exist (which is fine)
			output := patchResult.Result()
			if strings.Contains(output, "the server doesn't have a resource type") ||
				strings.Contains(output, "no matches for kind") {
				log.Infof("Agent CRD already deleted, skipping cleanup of %s/%s", namespace, name)
				continue
			}
			log.Warningf(
				"Could not remove finalizers from Agent CR %s/%s: %v - %s",
				namespace,
				name,
				patchResult.Err(),
				output,
			)
		}

		// Delete the Agent CR (force delete if needed)
		deleteCmd := fmt.Sprintf(
			"kubectl delete agent %s -n %s --ignore-not-found --timeout=30s --force --grace-period=0 2>&1",
			name,
			namespace,
		)
		deleteResult := utils.RunCommand(deleteCmd)
		if deleteResult.Err() != nil {
			// Check if error is because CRD doesn't exist (which is fine)
			output := deleteResult.Result()
			if strings.Contains(output, "the server doesn't have a resource type") ||
				strings.Contains(output, "no matches for kind") {
				log.Infof("Agent CRD already deleted, CR %s/%s is gone", namespace, name)
			} else {
				log.Warningf(
					"Could not delete Agent CR %s/%s: %v - %s",
					namespace,
					name,
					deleteResult.Err(),
					output,
				)
			}
		} else {
			log.Infof("Successfully deleted Agent CR %s/%s", namespace, name)
		}
	}

	// Give Kubernetes a moment to process the deletions
	time.Sleep(2 * time.Second)
	log.Info("Completed cleanup of all Agent CRs")
}

func EnsureReusableEnvironment() env.Func {
	return func(ctx context.Context, cfg *envconf.Config) (context.Context, error) {
		log.Info("Ensuring reusable Instana environment for next test")
		if resetRequested, reason := FullResetRequested(); resetRequested {
			log.Infof("Full reset requested: %s", reason)
			if err := runFullReset(ctx, cfg); err != nil {
				return ctx, err
			}
			ClearFullResetRequest()
			return ctx, nil
		}

		if err := fastResetInstanaResources(ctx, cfg); err != nil {
			if errors.Is(err, ErrFullResetRequired) {
				log.Infof("Fast reset unavailable (%v). Falling back to full cleanup", err)
				if err := runFullReset(ctx, cfg); err != nil {
					return ctx, err
				}
				ClearFullResetRequest()
				return ctx, nil
			}
			return ctx, err
		}

		if err := ensureInstanaNamespaceExists(ctx, cfg); err != nil {
			return ctx, fmt.Errorf("ensure namespace after fast cleanup: %w", err)
		}
		return ctx, nil
	}
}

// RequireFullResetAfterTest ensures that the next test run performs a full cleanup, regardless of the fast-path state.
func RequireFullResetAfterTest(t *testing.T, reason string) {
	t.Helper()
	t.Cleanup(func() {
		t.Logf("Test requested full reset: %s", reason)
		MarkFullResetRequired(reason)
	})
}

func RequireFullResetBeforeTest(t *testing.T, reason string) {
	t.Helper()
	t.Logf("Requesting full reset before test: %s", reason)
	MarkFullResetRequired(reason)
}

func CleanupSecretAfterTest(t *testing.T, namespace, name string) {
	t.Helper()
	t.Cleanup(func() {
		cmd := fmt.Sprintf("kubectl delete secret %s -n %s --ignore-not-found", name, namespace)
		p := utils.RunCommand(cmd)
		if p.Err() != nil {
			t.Logf(
				"Cleanup: Failed to delete secret %s/%s: %v (%s)",
				namespace,
				name,
				p.Err(),
				p.Out(),
			)
		} else {
			t.Logf("Cleanup: Deleted secret %s/%s", namespace, name)
		}
	})
}

func CleanupConfigMapAfterTest(t *testing.T, namespace, name string) {
	t.Helper()
	t.Cleanup(func() {
		cmd := fmt.Sprintf("kubectl delete configmap %s -n %s --ignore-not-found", name, namespace)
		p := utils.RunCommand(cmd)
		if p.Err() != nil {
			t.Logf(
				"Cleanup: Failed to delete configmap %s/%s: %v (%s)",
				namespace,
				name,
				p.Err(),
				p.Out(),
			)
		} else {
			t.Logf("Cleanup: Deleted configmap %s/%s", namespace, name)
		}
	})
}

func runFullReset(ctx context.Context, cfg *envconf.Config) error {
	if _, err := EnsureAgentRemoteDeletion()(ctx, cfg); err != nil {
		return err
	}
	if _, err := EnsureAgentNamespaceDeletion()(ctx, cfg); err != nil {
		return err
	}
	return ensureInstanaNamespaceExists(ctx, cfg)
}

func fastResetInstanaResources(ctx context.Context, cfg *envconf.Config) error {
	log.Info("Attempting fast cleanup of agent workloads")
	exists, err := namespaceExists(ctx, cfg)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("namespace %s missing: %w", cfg.Namespace(), ErrFullResetRequired)
	}

	image, err := currentOperatorImage(ctx, cfg)
	if err != nil {
		if errors.Is(err, ErrOperatorDeploymentNotFound) {
			return ErrFullResetRequired
		}
		return err
	}

	if desired := desiredDevBuildImage(); image != desired {
		log.Infof("Operator image %s does not match desired %s", image, desired)
		return ErrFullResetRequired
	}

	if _, err := DeleteAgentRemoteCRIfPresent()(ctx, cfg); err != nil {
		return fmt.Errorf("fast cleanup: delete agent remote CR failed: %w", err)
	}

	if _, err := DeleteAgentCRIfPresent()(ctx, cfg); err != nil {
		return fmt.Errorf("fast cleanup: delete agent CR failed: %w", err)
	}

	if err := waitForAgentWorkloadsToDisappear(ctx, cfg); err != nil {
		return err
	}

	log.Info("Fast cleanup completed")
	return nil
}

func waitForAgentWorkloadsToDisappear(ctx context.Context, cfg *envconf.Config) error {
	r, err := resources.New(cfg.Client().RESTConfig())
	if err != nil {
		return fmt.Errorf("initialize client for workload cleanup: %w", err)
	}
	r.WithNamespace(cfg.Namespace())
	conds := conditions.New(r)

	waitForDS := func(name string) error {
		ds := &appsv1.DaemonSet{}
		if err := r.Get(ctx, name, cfg.Namespace(), ds); apierrors.IsNotFound(err) {
			return nil
		} else if err != nil {
			return err
		}
		dsList := &appsv1.DaemonSetList{Items: []appsv1.DaemonSet{*ds}}
		return wait.For(conds.ResourcesDeleted(dsList), wait.WithTimeout(2*time.Minute))
	}

	waitForDeployment := func(name string) error {
		dep := &appsv1.Deployment{}
		if err := r.Get(ctx, name, cfg.Namespace(), dep); apierrors.IsNotFound(err) {
			return nil
		} else if err != nil {
			return err
		}
		depList := &appsv1.DeploymentList{Items: []appsv1.Deployment{*dep}}
		return wait.For(conds.ResourcesDeleted(depList), wait.WithTimeout(2*time.Minute))
	}

	if err := waitForDS(AgentDaemonSetName); err != nil {
		return fmt.Errorf("waiting for daemonset deletion (%v): %w", err, ErrFullResetRequired)
	}
	if err := waitForDeployment(K8sensorDeploymentName); err != nil {
		return fmt.Errorf("waiting for deployment deletion (%v): %w", err, ErrFullResetRequired)
	}
	return nil
}

func namespaceExists(ctx context.Context, cfg *envconf.Config) (bool, error) {
	r, err := resources.New(cfg.Client().RESTConfig())
	if err != nil {
		return false, fmt.Errorf("initialize client for namespace lookup: %w", err)
	}
	ns := &corev1.Namespace{}
	err = r.Get(ctx, cfg.Namespace(), cfg.Namespace(), ns)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func ensureInstanaNamespaceExists(ctx context.Context, cfg *envconf.Config) error {
	r, err := resources.New(cfg.Client().RESTConfig())
	if err != nil {
		return fmt.Errorf("initialize client to ensure namespace: %w", err)
	}
	ns := &corev1.Namespace{}
	err = r.Get(ctx, cfg.Namespace(), cfg.Namespace(), ns)
	if apierrors.IsNotFound(err) {
		log.Infof("Namespace %s missing, recreating", cfg.Namespace())
		ns = &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: cfg.Namespace(),
			},
		}
		return r.Create(ctx, ns)
	}
	return err
}

// On OpenShift we need to ensure the instana-agent service account gets permission to the privilged security context
// This action is only necessary once per OCP cluster as it is not tight to a namespace, but to a cluster
func AdjustOcpPermissionsIfNecessary() env.Func {
	return func(ctx context.Context, cfg *envconf.Config) (context.Context, error) {
		// Create a client to interact with the Kube API
		clientSet, err := kubernetes.NewForConfig(cfg.Client().RESTConfig())
		if err != nil {
			return ctx, fmt.Errorf("error creating a clientset: %v", err)
		}

		discoveryClient := discovery.NewDiscoveryClient(clientSet.RESTClient())
		apiGroups, err := discoveryClient.ServerGroups()
		if err != nil {
			return ctx, fmt.Errorf("failed to fetch apiGroups: %v", err)
		}

		isOpenShift := false
		for _, group := range apiGroups.Groups {
			if group.Name == "apps.openshift.io" {
				isOpenShift = true
				break
			}
		}

		if isOpenShift {
			command := "oc adm policy add-scc-to-user privileged -z instana-agent -n instana-agent"
			log.Infof(
				"OpenShift detected, adding instana-agent service account to SecurityContextConstraints via api, "+
					"command would be: %s\n",
				command,
			)

			// Define the GVR for SecurityContextConstraints
			sccGVR := schema.GroupVersionResource{
				Group:    "security.openshift.io",
				Version:  "v1",
				Resource: "securitycontextconstraints",
			}

			// Create a dynamic client
			dynamicClient, err := dynamic.NewForConfig(cfg.Client().RESTConfig())
			if err != nil {
				return ctx, fmt.Errorf("could not initialize dynamic client: %v", err)
			}

			// Get the SCC
			sccUnstructured, err := dynamicClient.Resource(sccGVR).
				Get(ctx, "privileged", metav1.GetOptions{})
			if err != nil {
				return ctx, fmt.Errorf("failed to get SecurityContextConstraints: %v", err)
			}

			// Extract users
			users, found, err := unstructured.NestedStringSlice(sccUnstructured.Object, "users")
			if err != nil {
				return ctx, fmt.Errorf("failed to get users from SCC: %v", err)
			}
			if !found {
				users = []string{}
			}

			// Check if service account is already in the list
			serviceAccountId := fmt.Sprintf(
				"system:serviceaccount:%s:%s",
				InstanaNamespace,
				"instana-agent",
			)
			userFound := slices.Contains(users, serviceAccountId)

			if userFound {
				log.Infof(
					"Security Context Constraint \"privileged\" already lists service account user: %v\n",
					serviceAccountId,
				)
				return ctx, nil
			}

			// Add service account to users
			users = append(users, serviceAccountId)
			if err := unstructured.SetNestedStringSlice(
				sccUnstructured.Object,
				users,
				"users",
			); err != nil {
				return ctx, fmt.Errorf("failed to set users in SCC: %v", err)
			}

			// Update the SCC
			_, err = dynamicClient.Resource(sccGVR).
				Update(ctx, sccUnstructured, metav1.UpdateOptions{})
			if err != nil {
				return ctx, fmt.Errorf(
					"could not update Security Context Constraints on OCP cluster: %v",
					err,
				)
			}

			return ctx, nil
		} else {
			// non-ocp environments do not require changes in the Security Context Constraints
			log.Info(
				"Cluster is not an OpenShift cluster, no need to adjust the security context constraints",
			)
		}
		return ctx, nil
	}
}

// Setup functions
func SetupOperatorDevBuild() e2etypes.StepFunc {
	return func(ctx context.Context, t *testing.T, cfg *envconf.Config) context.Context {
		ensureRegistrySecret(t, cfg)

		desiredImage := desiredDevBuildImage()
		imageMatches, err := operatorImageMatches(ctx, cfg, desiredImage)
		if err != nil {
			t.Fatalf("Failed to verify operator image: %v", err)
		}

		if !imageMatches {
			cmd := fmt.Sprintf(
				"bash -c 'cd .. && IMG=%s make install deploy'",
				desiredImage,
			)
			t.Logf("Deploy dev build by running: %s", cmd)
			p := utils.RunCommand(cmd)
			if p.Err() != nil {
				t.Fatal(
					"Error while deploying custom operator build",
					p.Command(),
					p.Err(),
					p.Out(),
					p.ExitCode(),
				)
			}
			t.Log("Deployment submitted")

			// Wait for CRD to be established after make install deploy
			// This prevents "create not allowed while custom resource definition is terminating" errors
			t.Log("Waiting for CRD to be established")
			crdClient, err := cfg.NewClient()
			if err != nil {
				t.Fatal(err)
			}

			// Wait for CRD to exist and be established (not terminating)
			err = wait.For(
				func(ctx context.Context) (bool, error) {
					crd := &unstructured.Unstructured{}
					crd.SetGroupVersionKind(schema.GroupVersionKind{
						Group:   "apiextensions.k8s.io",
						Version: "v1",
						Kind:    "CustomResourceDefinition",
					})
					err := crdClient.Resources().Get(ctx, "agents.instana.io", "", crd)
					if err != nil {
						return false, nil // CRD doesn't exist yet
					}

					// Check if CRD has deletionTimestamp (is terminating)
					deletionTimestamp, found, err := unstructured.NestedString(
						crd.Object,
						"metadata",
						"deletionTimestamp",
					)
					if err == nil && found && deletionTimestamp != "" {
						t.Log("CRD is terminating, waiting for new CRD to be created")
						return false, nil // CRD is being deleted, wait for new one
					}

					// Check if CRD is established
					conditions, found, err := unstructured.NestedSlice(
						crd.Object,
						"status",
						"conditions",
					)
					if err != nil || !found {
						return false, nil
					}
					for _, c := range conditions {
						condition := c.(map[string]interface{})
						if condition["type"] == "Established" && condition["status"] == "True" {
							return true, nil
						}
					}
					return false, nil
				},
				wait.WithTimeout(time.Minute*3),
				wait.WithInterval(time.Second*2),
			)
			if err != nil {
				t.Fatalf("CRD did not become established: %v", err)
			}
			t.Log("CRD is established and ready")
		} else {
			t.Logf("Operator already running desired image %s, skipping redeploy", desiredImage)
		}

		if err := ensureOperatorHasPullSecret(ctx, cfg); err != nil {
			t.Fatalf("Failed to ensure operator pull secret: %v", err)
		}

		// Wait for operator deployment to be ready before proceeding
		// This ensures the controller is fully started and watching for CRs
		// Fixes race condition where CR is created before controller is ready
		t.Log("Waiting for operator deployment to be ready")
		client, err := cfg.NewClient()
		if err != nil {
			t.Fatal(err)
		}
		dep := appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      InstanaOperatorDeploymentName,
				Namespace: cfg.Namespace(),
			},
		}

		// Wait for deployment to exist and be ready
		err = wait.For(
			conditions.New(client.Resources()).
				DeploymentConditionMatch(&dep, appsv1.DeploymentAvailable, corev1.ConditionTrue),
			wait.WithTimeout(time.Minute*2),
		)
		if err != nil {
			t.Fatalf("Operator deployment did not become ready: %v", err)
		}
		t.Log("Operator deployment is ready")

		return ctx
	}
}

func ensureRegistrySecret(t *testing.T, cfg *envconf.Config) {
	deleteCmd := fmt.Sprintf(
		"kubectl delete secret %s -n %s --ignore-not-found",
		InstanaTestCfg.ContainerRegistry.Name,
		cfg.Namespace(),
	)
	if p := utils.RunCommand(deleteCmd); p.Err() != nil {
		t.Fatalf("Error while deleting existing pull secret: %v (%s)", p.Err(), p.Out())
	}

	createCmd := fmt.Sprintf(
		"kubectl create secret -n %s docker-registry %s --docker-server=%s --docker-username=%s --docker-password=%s",
		cfg.Namespace(),
		InstanaTestCfg.ContainerRegistry.Name,
		InstanaTestCfg.ContainerRegistry.Host,
		InstanaTestCfg.ContainerRegistry.User,
		InstanaTestCfg.ContainerRegistry.Password,
	)
	if p := utils.RunCommand(createCmd); p.Err() != nil {
		t.Fatalf("Error while creating pull secret: %v (%s)", p.Err(), p.Out())
	}
	t.Log("Pull secret ready")
}

func operatorImageMatches(ctx context.Context, cfg *envconf.Config, expected string) (bool, error) {
	image, err := currentOperatorImage(ctx, cfg)
	if err != nil {
		if errors.Is(err, ErrOperatorDeploymentNotFound) {
			return false, nil
		}
		return false, err
	}
	return image == expected, nil
}

func ensureOperatorHasPullSecret(ctx context.Context, cfg *envconf.Config) error {
	r, err := resources.New(cfg.Client().RESTConfig())
	if err != nil {
		return fmt.Errorf("initialize client for operator patch: %w", err)
	}
	r.WithNamespace(cfg.Namespace())
	dep := &appsv1.Deployment{}
	if err := r.Get(ctx, InstanaOperatorDeploymentName, cfg.Namespace(), dep); err != nil {
		return fmt.Errorf("fetch operator deployment: %w", err)
	}

	for _, secret := range dep.Spec.Template.Spec.ImagePullSecrets {
		if secret.Name == InstanaTestCfg.ContainerRegistry.Name {
			return nil
		}
	}

	var replicas int32 = 1
	if dep.Spec.Replicas != nil {
		replicas = *dep.Spec.Replicas
	}

	if err := r.Patch(ctx, dep, k8s.Patch{
		PatchType: types.MergePatchType,
		Data: fmt.Appendf(
			nil,
			`{"spec":{ "replicas": 0, "template":{"spec": {"imagePullSecrets": [{"name": "%s"}]}}}}`,
			InstanaTestCfg.ContainerRegistry.Name,
		),
	}); err != nil {
		return fmt.Errorf("patch deployment to inject pull secret: %w", err)
	}

	if err := r.Patch(ctx, dep, k8s.Patch{
		PatchType: types.MergePatchType,
		Data:      fmt.Appendf(nil, `{"spec":{ "replicas": %d }}`, replicas),
	}); err != nil {
		return fmt.Errorf("scale deployment back after pull secret patch: %w", err)
	}
	return nil
}

func DeployAgentCr(agent *v1.InstanaAgent) e2etypes.StepFunc {
	return func(ctx context.Context, t *testing.T, cfg *envconf.Config) context.Context {
		client, err := cfg.NewClient()
		if err != nil {
			t.Fatal(err)
		}
		t.Log("Creating a new Agent CR")

		// Create Agent CR
		r := client.Resources(cfg.Namespace())
		err = v1.AddToScheme(r.GetScheme())
		if err != nil {
			t.Fatal("Could not add Agent CR to client scheme", err)
		}

		err = r.Create(ctx, agent)
		if err != nil {
			t.Fatal("Could not create Agent CR", err)
		}

		return ctx
	}
}

func UpdateAgentCr(agent *v1.InstanaAgent) e2etypes.StepFunc {
	return func(ctx context.Context, t *testing.T, cfg *envconf.Config) context.Context {
		client, err := cfg.NewClient()
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("Updating Agent CR %s/%s", cfg.Namespace(), agent.Name)

		r := client.Resources(cfg.Namespace())
		err = v1.AddToScheme(r.GetScheme())
		if err != nil {
			t.Fatal("Could not add Agent CR to client scheme", err)
		}

		// The operator may update readiness status between the get and update.
		err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
			existingAgent := &v1.InstanaAgent{}
			if err := r.Get(ctx, agent.Name, cfg.Namespace(), existingAgent); err != nil {
				return err
			}
			existingAgent.Spec = agent.Spec
			return r.Update(ctx, existingAgent)
		})
		if err != nil {
			t.Fatalf("Could not update Agent CR %s/%s: %v", cfg.Namespace(), agent.Name, err)
		}

		return ctx
	}
}

// Assess functions
func WaitForDeploymentToBecomeReady(name string) e2etypes.StepFunc {
	return func(ctx context.Context, t *testing.T, cfg *envconf.Config) context.Context {
		t.Logf("Waiting for deployment %s to become ready", name)
		client, err := cfg.NewClient()
		if err != nil {
			t.Fatal(err)
		}
		dep := appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: cfg.Namespace()},
		}

		conds := conditions.New(client.Resources())

		// A deployment can briefly disappear during release installs or reconciliation.
		// Keep fetching a fresh object until it exists and reports Available.
		err = wait.For(
			func(ctx context.Context) (done bool, err error) {
				dep = appsv1.Deployment{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: cfg.Namespace()},
				}
				if getErr := client.Resources().
					Get(ctx, name, cfg.Namespace(), &dep); getErr != nil {
					t.Log("Deployment not available yet, waiting for it to be created or recreated")
					return false, nil
				}

				for _, condition := range dep.Status.Conditions {
					if condition.Type == appsv1.DeploymentAvailable &&
						condition.Status == corev1.ConditionTrue {
						return true, nil
					}
				}

				done, err = conds.DeploymentConditionMatch(
					&dep,
					appsv1.DeploymentAvailable,
					corev1.ConditionTrue,
				)(ctx)
				return done, err
			},
			wait.WithTimeout(time.Minute*3),
			wait.WithInterval(5*time.Second),
		)
		if err != nil {
			PrintOperatorLogs(ctx, cfg, t)
			PrintNamespaceEvents(t, cfg.Namespace())

			// Add kubectl describe deployment to debug why the deployment failed to become ready
			t.Logf("Running kubectl describe deployment %s to debug deployment issues", name)
			p := utils.RunCommand(
				fmt.Sprintf("kubectl describe deployment %s -n %s", name, cfg.Namespace()),
			)
			t.Logf("====== Deployment %s description start ======", name)
			t.Log(p.Out())
			if p.Err() != nil {
				t.Logf("Error running kubectl describe: %v", p.Err())
			}
			t.Logf("====== Deployment %s description end ======", name)

			t.Fatal(err)
		}
		t.Logf("Deployment %s is ready", name)
		return ctx
	}
}

func PrintNamespaceEvents(t *testing.T, namespace string) {
	t.Helper()

	p := utils.RunCommand(
		fmt.Sprintf("kubectl get events -n %s --sort-by=.lastTimestamp", namespace),
	)
	t.Logf("====== Namespace %s events start ======", namespace)
	t.Log(p.Out())
	if p.Err() != nil {
		t.Logf("Error collecting namespace events: %v", p.Err())
	}
	t.Logf("====== Namespace %s events end ======", namespace)
}

// optional argument for the custom daemons set name
func WaitForAgentDaemonSetToBecomeReady(args ...string) e2etypes.StepFunc {
	var daemonSetName string
	if len(args) > 0 && args[0] != "" {
		daemonSetName = args[0]
	} else {
		daemonSetName = AgentDaemonSetName
	}
	return func(ctx context.Context, t *testing.T, cfg *envconf.Config) context.Context {
		t.Logf("Waiting for DaemonSet %s is ready", daemonSetName)
		client, err := cfg.NewClient()
		if err != nil {
			t.Fatal(err)
		}

		conds := conditions.New(client.Resources())

		// A DaemonSet can briefly disappear during release upgrades or reconciliation.
		// Keep fetching a fresh object until it exists and is ready.
		err = wait.For(
			func(ctx context.Context) (bool, error) {
				ds := appsv1.DaemonSet{
					ObjectMeta: metav1.ObjectMeta{Name: daemonSetName, Namespace: cfg.Namespace()},
				}
				// Explicit Get (DaemonSetReady fetches again) so that NotFound can be told apart
				// from other errors, which must fail the wait instead of being retried until timeout.
				if getErr := client.Resources().
					Get(ctx, daemonSetName, cfg.Namespace(), &ds); getErr != nil {
					if apierrors.IsNotFound(getErr) {
						t.Logf(
							"DaemonSet %s not available yet, waiting for it to be created or recreated",
							daemonSetName,
						)
						return false, nil
					}
					return false, getErr
				}

				done, matchErr := conds.DaemonSetReady(&ds)(ctx)
				if matchErr != nil {
					if apierrors.IsNotFound(matchErr) {
						t.Logf(
							"DaemonSet %s disappeared while checking readiness, retrying",
							daemonSetName,
						)
						return false, nil
					}
					return false, matchErr
				}
				if !done {
					return false, nil
				}

				// DaemonSetReady also passes for 0 == 0 right after (re)creation, before the DaemonSet
				// controller has scheduled anything. Require a processed spec with at least one pod.
				if ds.Status.ObservedGeneration < ds.Generation ||
					ds.Status.DesiredNumberScheduled == 0 {
					t.Logf(
						"DaemonSet %s not yet processed by the DaemonSet controller, waiting",
						daemonSetName,
					)
					return false, nil
				}
				return true, nil
			},
			wait.WithTimeout(time.Minute*5),
			wait.WithInterval(5*time.Second),
		)
		if err != nil {
			PrintOperatorLogs(ctx, cfg, t)

			// Add kubectl describe daemonset to debug why the daemonset failed to become ready
			t.Logf("Running kubectl describe daemonset %s to debug daemonset issues", daemonSetName)
			p := utils.RunCommand(
				fmt.Sprintf("kubectl describe daemonset %s -n %s", daemonSetName, cfg.Namespace()),
			)
			t.Logf("====== DaemonSet %s description start ======", daemonSetName)
			t.Log(p.Out())
			if p.Err() != nil {
				t.Logf("Error running kubectl describe: %v", p.Err())
			}
			t.Logf("====== DaemonSet %s description end ======", daemonSetName)

			t.Fatal(err)
		}
		t.Logf("DaemonSet %s is ready", daemonSetName)
		return ctx
	}
}

func EnsureOldControllerManagerDeploymentIsNotRunning() e2etypes.StepFunc {
	return func(ctx context.Context, t *testing.T, cfg *envconf.Config) context.Context {
		t.Logf("Ensuring the old deployment %s is not running", InstanaOperatorOldDeploymentName)
		client, err := cfg.NewClient()
		if err != nil {
			t.Fatal(err)
		}
		dep := appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      InstanaOperatorOldDeploymentName,
				Namespace: cfg.Namespace(),
			},
		}
		err = wait.For(
			conditions.New(client.Resources()).ResourceDeleted(&dep),
			wait.WithTimeout(time.Minute*2),
		)
		if err != nil {
			PrintOperatorLogs(ctx, cfg, t)
			t.Fatal(err)
		}
		t.Logf("Deployment %s is deleted", InstanaOperatorOldDeploymentName)
		return ctx
	}
}

func EnsureOldClusterRoleIsGone() e2etypes.StepFunc {
	return func(ctx context.Context, t *testing.T, cfg *envconf.Config) context.Context {
		t.Logf("Ensuring the old clusterrole %s is not running", InstanaOperatorOldClusterRoleName)
		client, err := cfg.NewClient()
		if err != nil {
			t.Fatal(err)
		}
		clusterrole := rbacv1.ClusterRole{
			ObjectMeta: metav1.ObjectMeta{Name: InstanaOperatorOldClusterRoleName},
		}
		err = wait.For(
			conditions.New(client.Resources()).ResourceDeleted(&clusterrole),
			wait.WithTimeout(time.Minute*2),
		)
		if err != nil {
			PrintOperatorLogs(ctx, cfg, t)
			t.Fatal(err)
		}
		t.Logf("ClusteRole %s is deleted", InstanaOperatorOldClusterRoleName)
		return ctx
	}
}

func EnsureOldClusterRoleBindingIsGone() e2etypes.StepFunc {
	return func(ctx context.Context, t *testing.T, cfg *envconf.Config) context.Context {
		t.Logf(
			"Ensuring the old clusterrolebinding %s is not running",
			InstanaOperatorOldClusterRoleBindingName,
		)
		client, err := cfg.NewClient()
		if err != nil {
			t.Fatal(err)
		}
		clusterrolebinding := rbacv1.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: InstanaOperatorOldClusterRoleBindingName},
		}
		err = wait.For(
			conditions.New(client.Resources()).ResourceDeleted(&clusterrolebinding),
			wait.WithTimeout(time.Minute*2),
		)
		if err != nil {
			PrintOperatorLogs(ctx, cfg, t)
			t.Fatal(err)
		}
		t.Logf("ClusteRoleBinding %s is deleted", InstanaOperatorOldClusterRoleBindingName)
		return ctx
	}
}

func WaitForAgentSuccessfulBackendConnection() e2etypes.StepFunc {
	return func(ctx context.Context, t *testing.T, cfg *envconf.Config) context.Context {
		t.Log("Searching for successful backend connection in agent logs")
		clientSet, err := kubernetes.NewForConfig(cfg.Client().RESTConfig())
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Second)

		connectionSuccessful := false
		var buf *bytes.Buffer
		for range 9 {
			t.Log("Sleeping 20 seconds")
			time.Sleep(20 * time.Second)
			t.Log("Fetching logs")

			// Re-fetch pod list to handle pod recreation during upgrades
			podList, err := clientSet.CoreV1().
				Pods(cfg.Namespace()).
				List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/component=instana-agent"})
			if err != nil {
				t.Fatal(err)
			}
			if len(podList.Items) == 0 {
				t.Fatal("No pods found")
			}

			logReq := clientSet.CoreV1().
				Pods(cfg.Namespace()).
				GetLogs(podList.Items[0].Name, &corev1.PodLogOptions{})
			podLogs, err := logReq.Stream(ctx)
			if err != nil {
				t.Logf(
					"Could not stream logs from pod %s: %v, will retry",
					podList.Items[0].Name,
					err,
				)
				continue
			}
			defer podLogs.Close()

			buf = new(bytes.Buffer)
			_, err = io.Copy(buf, podLogs)

			if err != nil {
				t.Logf("Error copying logs from pod %s: %v, will retry", podList.Items[0].Name, err)
				continue
			}
			if strings.Contains(buf.String(), "Connected using HTTP/2 to") {
				t.Log("Connection established correctly")
				connectionSuccessful = true
				break
			} else {
				t.Log("Could not find working connection in log of the first pod yet")
			}
		}
		if !connectionSuccessful {
			t.Fatal("Agent pod did not log successful connection, dumping log", buf.String())
		}
		return ctx
	}
}

func ValidateAgentMultiBackendConfiguration() e2etypes.StepFunc {
	return func(ctx context.Context, t *testing.T, cfg *envconf.Config) context.Context {
		log.Infof("Fetching secret %s", InstanaAgentConfigSecretName)
		// Create a client to interact with the Kube API
		r, err := resources.New(cfg.Client().RESTConfig())
		if err != nil {
			t.Fatal(err)
		}

		// Check if namespace exist, otherwise just skip over it
		instanaAgentConfigSecret := &corev1.Secret{}
		err = r.Get(ctx, InstanaAgentConfigSecretName, InstanaNamespace, instanaAgentConfigSecret)
		if err != nil {
			t.Fatal("Secret could not be fetched", InstanaAgentConfigSecretName, err)
		}

		firstBackendConfigString := string(
			instanaAgentConfigSecret.Data["com.instana.agent.main.sender.Backend-1.cfg"],
		)
		expectedFirstBackendConfigString := "host=first-backend.instana.io\nport=443\nprotocol=HTTP/2\nkey=xxx\n"
		secondBackendConfigString := string(
			instanaAgentConfigSecret.Data["com.instana.agent.main.sender.Backend-2.cfg"],
		)
		expectedSecondBackendConfigString := "host=second-backend.instana.io\nport=443\nprotocol=HTTP/2\nkey=yyy\n"

		if firstBackendConfigString != expectedFirstBackendConfigString {
			t.Error(
				"First backend does not match the expected string",
				firstBackendConfigString,
				expectedFirstBackendConfigString,
			)
		} else {
			t.Log("First backend config confirmed")
		}
		if secondBackendConfigString != expectedSecondBackendConfigString {
			t.Error(
				"Second backend does not match the expected string",
				secondBackendConfigString,
				expectedSecondBackendConfigString,
			)
		} else {
			t.Log("Second backend config confirmed")
		}

		pods := &corev1.PodList{}
		listOps := resources.WithLabelSelector("app.kubernetes.io/component=instana-agent")
		err = r.List(ctx, pods, listOps)
		if err != nil || pods.Items == nil {
			t.Error("error while getting pods", err)
		}
		var stdout, stderr bytes.Buffer
		podName := pods.Items[0].Name
		containerName := "instana-agent"

		backendCheckMatrix := []struct {
			fileSuffix            string
			expectedBackendString string
		}{
			{
				fileSuffix:            "1",
				expectedBackendString: "first-backend.instana.io",
			},
			{
				fileSuffix:            "2",
				expectedBackendString: "second-backend.instana.io",
			},
		}

		for _, currentBackend := range backendCheckMatrix {
			if err := r.ExecInPod(
				ctx,
				cfg.Namespace(),
				podName,
				containerName,
				[]string{
					"cat",
					fmt.Sprintf(
						"/opt/instana/agent/etc/instana/com.instana.agent.main.sender.Backend-%s.cfg",
						currentBackend.fileSuffix,
					),
				},
				&stdout,
				&stderr,
			); err != nil {
				t.Log(stderr.String())
				t.Error(err)
			}
			if strings.Contains(stdout.String(), currentBackend.expectedBackendString) {
				t.Logf(
					"ExecInPod returned expected backend config for file "+
						"/opt/instana/agent/etc/instana/com.instana.agent.main.sender.Backend-%s.cfg",
					currentBackend.fileSuffix,
				)
			} else {
				t.Error(
					fmt.Sprintf(
						"Expected to find %s in file /opt/instana/agent/etc/instana/com.instana.agent.main.sender.Backend-%s.cfg",
						currentBackend.expectedBackendString,
						currentBackend.fileSuffix,
					),
					stdout.String(),
				)
			}
		}

		return ctx
	}
}

func ValidateSecretsMountedFromExtraVolume() e2etypes.StepFunc {
	return func(ctx context.Context, t *testing.T, cfg *envconf.Config) context.Context {
		log.Infof("Fetching secret %s", InstanaAgentConfigSecretName)
		// Create a client to interact with the Kube API
		r, err := resources.New(cfg.Client().RESTConfig())
		if err != nil {
			t.Fatal(err)
		}

		// Check if namespace exist, otherwise just skip over it
		instanaAgentConfigSecret := &corev1.Secret{}
		err = r.Get(ctx, InstanaAgentConfigSecretName, InstanaNamespace, instanaAgentConfigSecret)
		if err != nil {
			t.Fatal("Secret could not be fetched", InstanaAgentConfigSecretName, err)
		}

		pods := &corev1.PodList{}
		listOps := resources.WithLabelSelector("app.kubernetes.io/component=instana-agent")
		err = r.List(ctx, pods, listOps)
		if err != nil || pods.Items == nil {
			t.Error("error while getting pods", err)
		}
		var stdout, stderr bytes.Buffer
		podName := pods.Items[0].Name
		containerName := "instana-agent"

		secretFileMatrix := []struct {
			path    string
			content string
		}{
			{
				path:    "/secrets/key",
				content: "xxx",
			},
			{
				path:    "/secrets/key-1",
				content: "yyy",
			},
		}

		for _, currentFile := range secretFileMatrix {
			if err := r.ExecInPod(
				ctx,
				cfg.Namespace(),
				podName,
				containerName,
				[]string{"cat", currentFile.path},
				&stdout,
				&stderr,
			); err != nil {
				t.Log(stderr.String())
				t.Error(err)
			}
			if strings.Contains(stdout.String(), "xxx") {
				t.Logf("ExecInPod returned expected secret value from file %s", currentFile.path)
			} else {
				t.Error(
					fmt.Sprintf(
						"Expected to find %s in file %s",
						currentFile.content,
						currentFile.path,
					),
					stdout.String(),
				)
			}
		}

		return ctx
	}
}

// Helper to produce test structs
func NewAgentCr() v1.InstanaAgent {
	enabled := true

	return v1.InstanaAgent{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "instana-agent",
			Namespace: InstanaNamespace,
		},
		Spec: v1.InstanaAgentSpec{
			Zone: v1.Name{
				Name: "e2e",
			},
			// ensure to not overlap between concurrent test runs on different clusters, randomize cluster name, but have consistent zone
			Cluster: v1.Name{Name: envconf.RandomName("e2e", 9)},
			Agent: v1.BaseAgentSpec{
				Key:          InstanaTestCfg.InstanaBackend.AgentKey,
				EndpointHost: InstanaTestCfg.InstanaBackend.EndpointHost,
				EndpointPort: strconv.Itoa(InstanaTestCfg.InstanaBackend.EndpointPort),
			},
			OpenTelemetry: v1.OpenTelemetry{
				Enabled: v1.Enabled{Enabled: &enabled},
				GRPC:    v1.OpenTelemetryPortConfig{Enabled: &enabled},
				HTTP:    v1.OpenTelemetryPortConfig{Enabled: &enabled},
			},
		},
	}
}

func PrintOperatorLogs(ctx context.Context, cfg *envconf.Config, t *testing.T) {
	p := utils.RunCommand(
		fmt.Sprintf(
			"kubectl logs deployment/instana-agent-controller-manager -n %s",
			cfg.Namespace(),
		),
	)
	t.Log("====== Operator logs start ======", p.Out())
	t.Log(p.Out())
	t.Log("====== Operator logs end ======", p.Out())
}
