package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
	"github.com/klados-io/klados/internal/version"
)

// PreviewSummary is the structured output designed for both humans and AI coding agents.
type PreviewSummary struct {
	Name               string                             `json:"name"`
	Namespace          string                             `json:"namespace"`
	ObservedGeneration int64                              `json:"observedGeneration,omitempty"`
	TargetService      string                             `json:"targetService,omitempty"`
	Image              string                             `json:"image,omitempty"`
	Services           []previewv1alpha1.ServiceStatus    `json:"services,omitempty"`
	SkippedServices    []previewv1alpha1.SkippedService   `json:"skippedServices,omitempty"`
	Phase              previewv1alpha1.PreviewPhase       `json:"phase"`
	PreviewURL         string                             `json:"previewUrl,omitempty"`
	RoutingHeader      string                             `json:"routingHeader,omitempty"`
	CurlExample        string                             `json:"curlExample,omitempty"`
	Resources          []previewv1alpha1.ResourceStatus   `json:"resources,omitempty"`
	ExpiresAt          string                             `json:"expiresAt,omitempty"`
	Conditions         []previewv1alpha1.PreviewCondition `json:"conditions,omitempty"`
}

func summarizePreview(p *previewv1alpha1.PreviewEnvironment) PreviewSummary {
	svcs := p.Status.Services
	if len(svcs) == 0 {
		for _, specSvc := range p.EffectiveServices() {
			svcs = append(svcs, previewv1alpha1.ServiceStatus{
				TargetService: specSvc.TargetService,
				WorkloadKind:  specSvc.WorkloadKind,
				WorkloadName:  p.WorkloadNameFor(specSvc.TargetService),
				Image:         specSvc.Image,
			})
		}
	}

	targetService := p.Spec.TargetService
	image := p.Spec.Image
	if targetService == "" && len(svcs) > 0 {
		names := make([]string, len(svcs))
		for i, s := range svcs {
			names[i] = s.TargetService
		}
		targetService = strings.Join(names, ",")
		image = svcs[0].Image
	} else if image == "" && len(svcs) > 0 {
		image = svcs[0].Image
	}

	s := PreviewSummary{
		Name:               p.Name,
		Namespace:          p.Namespace,
		ObservedGeneration: p.Status.ObservedGeneration,
		TargetService:      targetService,
		Image:              image,
		Services:           svcs,
		SkippedServices:    p.Status.SkippedServices,
		Phase:              p.Status.Phase,
		PreviewURL:         p.Status.PreviewURL,
		RoutingHeader:      p.Status.RoutingHeader,
		Resources:          p.Status.Resources,
		ExpiresAt:          p.Status.ExpiresAt,
		Conditions:         p.Status.Conditions,
	}
	if s.Phase == "" {
		s.Phase = previewv1alpha1.PhasePending
	}
	if s.PreviewURL != "" {
		if s.RoutingHeader != "" {
			s.CurlExample = fmt.Sprintf("curl -H '%s' %s", s.RoutingHeader, s.PreviewURL)
		} else {
			s.CurlExample = fmt.Sprintf("curl %s", s.PreviewURL)
		}
	}
	return s
}

// printProblems lists the conditions that keep a preview from being Ready, and incomplete copies.
func printProblems(w io.Writer, s PreviewSummary) {
	running := s.Phase == previewv1alpha1.PhaseReady || s.Phase == previewv1alpha1.PhaseSleeping
	header := "Problems:\n"
	seen := map[string]bool{}
	for _, c := range s.Conditions {
		if c.Status != "False" || seen[c.Message] || (running && c.Type != "BaselineComplete") {
			continue
		}
		seen[c.Message] = true
		fmt.Fprintf(w, "%s  - %s: %s (%s)\n", header, c.Type, c.Message, c.Reason)
		header = ""
	}
}

func printSummary(w io.Writer, s PreviewSummary, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(s)
	}
	fmt.Fprintf(w, "Preview:   %s/%s\n", s.Namespace, s.Name)
	fmt.Fprintf(w, "Phase:     %s\n", s.Phase)
	if len(s.Services) > 1 {
		fmt.Fprintln(w, "Services:")
		for _, svc := range s.Services {
			urlPart := ""
			if svc.PreviewURL != "" {
				urlPart = " -> " + svc.PreviewURL
			}
			meshPart := ""
			if svc.MeshRouteName != "" {
				meshPart = " mesh=" + svc.MeshRouteName
			}
			msgPart := ""
			if svc.Message != "" {
				msgPart = " (" + svc.Message + ")"
			}
			manifestTag := ""
			if svc.CreatedFromManifest {
				manifestTag = " [new]"
			} else if svc.ManifestPatched {
				manifestTag = " [patched]"
			}
			devTag := ""
			if svc.DevMode != "" {
				devTag = " [dev:" + string(svc.DevMode) + "]"
			}
			fmt.Fprintf(w, "  - %s (%s)%s%s ready=%v%s%s%s\n", svc.TargetService, svc.Image, manifestTag, devTag, svc.Ready, meshPart, urlPart, msgPart)
		}
	} else if s.TargetService != "" {
		fmt.Fprintf(w, "Service:   %s (%s)\n", s.TargetService, s.Image)
		if len(s.Services) == 1 && s.Services[0].Message != "" {
			fmt.Fprintf(w, "Message:   %s\n", s.Services[0].Message)
		}
	}
	if len(s.SkippedServices) > 0 {
		fmt.Fprintln(w, "Skipped (refused by policy; the baseline serves them):")
		for _, sk := range s.SkippedServices {
			fmt.Fprintf(w, "  - %s: %s (%s)\n", sk.TargetService, sk.Reason, sk.Message)
		}
	}
	printProblems(w, s)
	if s.PreviewURL != "" {
		fmt.Fprintf(w, "URL:       %s\n", s.PreviewURL)
	}
	if s.RoutingHeader != "" {
		fmt.Fprintf(w, "Header:    %s\n", s.RoutingHeader)
	}
	if s.CurlExample != "" {
		fmt.Fprintf(w, "Curl:      %s\n", s.CurlExample)
	}
	if len(s.Resources) > 0 {
		fmt.Fprintln(w, "Resources:")
		for _, r := range s.Resources {
			msgPart := ""
			if r.Message != "" {
				msgPart = " (" + r.Message + ")"
			}
			fmt.Fprintf(w, "  - %s (%s) ready=%v%s\n", r.Name, r.Type, r.Ready, msgPart)
		}
	}
	if s.ExpiresAt != "" {
		fmt.Fprintf(w, "Expires:   %s\n", s.ExpiresAt)
	}
	return nil
}

type globalFlags struct {
	namespace  string
	kubeconfig string
	asJSON     bool
}

func loadRESTConfig(kubeconfigPath string) (*rest.Config, error) {
	loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfigPath != "" {
		loadingRules.ExplicitPath = kubeconfigPath
	}
	configOverrides := &clientcmd.ConfigOverrides{}
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, configOverrides).ClientConfig()
	if err != nil {
		return nil, err
	}
	if cfg.QPS == 0 {
		cfg.QPS = 50
	}
	if cfg.Burst == 0 {
		cfg.Burst = 100
	}
	return cfg, nil
}

func newKubeClient(kubeconfigPath string) (client.Client, *kubernetes.Clientset, error) {
	cfg, err := loadRESTConfig(kubeconfigPath)
	if err != nil {
		return nil, nil, fmt.Errorf("load kubeconfig: %w", err)
	}
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(gatewayv1.Install(scheme))
	utilruntime.Must(previewv1alpha1.AddToScheme(scheme))

	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		return nil, nil, fmt.Errorf("create controller-runtime client: %w", err)
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("create kubernetes clientset: %w", err)
	}
	return c, cs, nil
}

// NewRootCmd constructs the root klados command.
func NewRootCmd() *cobra.Command {
	gf := &globalFlags{}

	rootCmd := &cobra.Command{
		Use:     "klados",
		Short:   "Deploy, inspect, and tear down ephemeral PreviewEnvironments",
		Long:    "klados is a fast CLI for developers and AI coding agents to manage Klados PreviewEnvironment resources.",
		Version: version.String(),
	}

	rootCmd.PersistentFlags().StringVarP(&gf.namespace, "namespace", "n", "staging", "Kubernetes namespace for PreviewEnvironment resources")
	rootCmd.PersistentFlags().StringVar(&gf.kubeconfig, "kubeconfig", os.Getenv("KUBECONFIG"), "Path to kubeconfig file")
	rootCmd.PersistentFlags().BoolVar(&gf.asJSON, "json", false, "Output machine-readable JSON (ideal for CI and AI coding agents)")

	rootCmd.AddCommand(
		newUpCmd(gf),
		newDevCmd(gf),
		newDiffCmd(gf),
		newStatusCmd(gf),
		newListCmd(gf),
		newLogsCmd(gf),
		newRenewCmd(gf),
		newDownCmd(gf),
		newVersionCmd(gf),
	)

	return rootCmd
}
