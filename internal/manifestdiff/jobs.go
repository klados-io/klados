package manifestdiff

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	batchv1 "k8s.io/api/batch/v1"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

const (
	hookPreProvision = "preProvision"
	hookPostReady    = "postReady"
)

// jobHookPhase maps a Job's helm.sh/hook annotation to a preview hook phase. Plain Jobs run before the
// workloads. It returns "" for Jobs that are not part of an install or upgrade, such as helm test.
func jobHookPhase(job *batchv1.Job) string {
	hook, isHelmHook := job.Annotations["helm.sh/hook"]
	if !isHelmHook {
		return hookPreProvision
	}
	for _, event := range strings.Split(hook, ",") {
		switch strings.TrimSpace(event) {
		case "pre-install", "pre-upgrade":
			return hookPreProvision
		case "post-install", "post-upgrade":
			return hookPostReady
		}
	}
	return ""
}

// jobToHook converts a Job that needs nothing but its container's image, command and environment.
func jobToHook(job *batchv1.Job) (hook previewv1alpha1.HookJobSpec, problem string) {
	pod := job.Spec.Template.Spec
	switch {
	case len(pod.Containers) == 0:
		return hook, "the Job has no containers"
	case len(pod.Containers) > 1:
		return hook, "the Job has more than one container"
	case len(pod.InitContainers) > 0:
		return hook, "the Job has init containers"
	case len(pod.Volumes) > 0:
		return hook, "the Job mounts volumes"
	case pod.Containers[0].WorkingDir != "":
		return hook, "the Job sets workingDir"
	}
	ctr := pod.Containers[0]
	hook = previewv1alpha1.HookJobSpec{
		Name:           job.Name,
		Image:          ctr.Image,
		Command:        ctr.Command,
		Args:           ctr.Args,
		EnvFrom:        ctr.EnvFrom,
		TimeoutSeconds: job.Spec.ActiveDeadlineSeconds,
		BackoffLimit:   job.Spec.BackoffLimit,
		RunPolicy:      "OnUpdate",
		FromManifest:   true,
	}
	for _, e := range ctr.Env {
		hook.Env = append(hook.Env, previewv1alpha1.EnvVarOverride{Name: e.Name, Value: e.Value, ValueFrom: e.ValueFrom})
	}
	return *hook.DeepCopy(), ""
}

// ConvertJobsToHooks turns the new and changed Jobs that ComputeDiff reported as unsupported into
// preview hooks. Jobs that cannot run as a hook stay unsupported, with the reason.
func ConvertJobsToHooks(head *ManifestSet, res *DiffResult) {
	weight := func(name string) int {
		w, _ := strconv.Atoi(head.Jobs[name].Annotations["helm.sh/hook-weight"])
		return w
	}
	var names []string
	actions := map[string]ChangeAction{}
	res.Summary.Unsupported = slices.DeleteFunc(res.Summary.Unsupported, func(u UnsupportedChange) bool {
		if u.Kind != "Job" || u.Action == ActionDeleted || head.Jobs[u.Name] == nil {
			return false
		}
		names = append(names, u.Name)
		actions[u.Name] = u.Action
		return true
	})
	sort.SliceStable(names, func(i, j int) bool {
		if wi, wj := weight(names[i]), weight(names[j]); wi != wj {
			return wi < wj
		}
		return names[i] < names[j]
	})
	for _, name := range names {
		job := head.Jobs[name]
		action := actions[name]
		if action == "" {
			action = ActionAdded
		}
		phase := jobHookPhase(job)
		hook, problem := jobToHook(job)
		if phase == "" {
			problem = fmt.Sprintf("helm.sh/hook %q does not run on install or upgrade", job.Annotations["helm.sh/hook"])
		}
		if problem != "" {
			res.Summary.Unsupported = append(res.Summary.Unsupported, UnsupportedChange{
				APIVersion: "batch/v1", Kind: "Job", Name: name, Action: action,
				Reason: "cannot run as a preview hook: " + problem,
			})
			continue
		}
		if sa := job.Spec.Template.Spec.ServiceAccountName; sa != "" {
			res.Summary.Warnings = append(res.Summary.Warnings,
				fmt.Sprintf("Job %q sets serviceAccountName=%q, which previews do not allow; it runs with the default ServiceAccount", name, sa))
		}
		if res.Hooks == nil {
			res.Hooks = &previewv1alpha1.HooksSpec{}
		}
		if phase == hookPostReady {
			res.Hooks.PostReady = append(res.Hooks.PostReady, hook)
		} else {
			res.Hooks.PreProvision = append(res.Hooks.PreProvision, hook)
		}
		res.Summary.Hooks = append(res.Summary.Hooks, ResourceChange{Kind: "Job", Name: name, Action: action, Detail: phase})
	}
}
