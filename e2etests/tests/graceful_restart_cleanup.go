// SPDX-License-Identifier:Apache-2.0

package tests

import (
	"fmt"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/openperouter/openperouter/api/v1alpha1"
	"github.com/openperouter/openperouter/e2etests/pkg/config"
	"github.com/openperouter/openperouter/e2etests/pkg/infra"
	"github.com/openperouter/openperouter/e2etests/pkg/openperouter"
	clientset "k8s.io/client-go/kubernetes"
)

// stripUnderlayGracefulRestart re-applies the default underlay without
// graceful-restart and waits until every router applied the per-neighbor
// graceful-restart-disable lines.
//
// Deleting an underlay while its sessions are still GR-negotiated kills them
// without a NOTIFICATION, and the fabric leaves (GR helpers) then retain the
// router's routes as stale for the restart time. The stale paths keep
// attracting traffic and blackhole the specs that run next, so the
// capability must be withdrawn on the live sessions first: the resulting
// reset makes the leaves flush the routes immediately.
func stripUnderlayGracefulRestart(cs clientset.Interface) {
	By("stripping graceful-restart from the underlay before cleanup")
	Expect(Updater.Update(config.Resources{
		Underlays: []v1alpha1.Underlay{infra.Underlay(infra.Default)},
	})).To(Succeed())

	Eventually(func() error {
		return routersAppliedGracefulRestartDisable(cs)
	}, 2*time.Minute, 5*time.Second).Should(Succeed())
}

func routersAppliedGracefulRestartDisable(cs clientset.Interface) error {
	routers, err := openperouter.Get(cs, HostMode)
	if err != nil {
		return err
	}
	for router := range routers.GetExecutors() {
		running, err := router.Exec("vtysh", "-c", "show running-config")
		if err != nil {
			return fmt.Errorf("reading running config of router %s: %w", router.Name(), err)
		}
		if !strings.Contains(running, "graceful-restart-disable") {
			return fmt.Errorf("router %s has not applied graceful-restart-disable yet", router.Name())
		}
	}
	return nil
}
