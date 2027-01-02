//go:build e2e

package harness

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// envoyLogFlush is how long Envoy can keep access log lines in memory.
const envoyLogFlush = 11 * time.Second

// EnvoyRouteLog returns what the gateway's Envoy logged about a route: its
// access log and the WAF rules that matched. It also says if Envoy restarted.
// For failure messages only: it first waits for Envoy to write its access log.
func (k *Kube) EnvoyRouteLog(ctx context.Context, gatewayNamespace, route string) string {
	time.Sleep(envoyLogFlush)
	pods := k.Clientset.CoreV1().Pods("envoy-gateway-system")
	list, err := pods.List(ctx, metav1.ListOptions{LabelSelector: "gateway.envoyproxy.io/owning-gateway-namespace=" + gatewayNamespace})
	if err != nil {
		return err.Error()
	}
	var out strings.Builder
	for _, pod := range list.Items {
		for _, c := range pod.Status.ContainerStatuses {
			if c.Name != "envoy" {
				continue
			}
			fmt.Fprintf(&out, "== %s: %d restarts, last state %+v\n", pod.Name, c.RestartCount, c.LastTerminationState.Terminated)
			for _, previous := range []bool{true, false} {
				if previous && c.RestartCount == 0 {
					continue
				}
				logs, err := pods.GetLogs(pod.Name, &corev1.PodLogOptions{Container: "envoy", Previous: previous}).DoRaw(ctx)
				if err != nil {
					fmt.Fprintln(&out, err)
					continue
				}
				var lines []string
				for line := range strings.Lines(string(logs)) {
					if strings.Contains(line, route) {
						line = strings.TrimSpace(line)
						lines = append(lines, line[:min(len(line), 1200)])
					}
				}
				if previous {
					all := strings.Split(strings.TrimSpace(string(logs)), "\n")
					lines = append(lines, "-- last lines before the restart")
					lines = append(lines, all[max(0, len(all)-15):]...)
				}
				fmt.Fprintln(&out, strings.Join(lines[max(0, len(lines)-60):], "\n"))
			}
		}
	}
	return out.String()
}
