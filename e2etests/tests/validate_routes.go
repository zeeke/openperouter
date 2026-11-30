// SPDX-License-Identifier:Apache-2.0

package tests

import (
	"fmt"
	"time"

	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/openperouter/openperouter/api/v1alpha1"
	"github.com/openperouter/openperouter/e2etests/pkg/executor"
	"github.com/openperouter/openperouter/e2etests/pkg/frr"
	"github.com/openperouter/openperouter/e2etests/pkg/infra"
	"github.com/openperouter/openperouter/e2etests/pkg/ipfamily"
	"github.com/openperouter/openperouter/e2etests/pkg/openperouter"

	corev1 "k8s.io/api/core/v1"
)

// routeRefreshGrace is how long a missing prefix is tolerated before the
// check asks the routers to re-announce their RIBs.
const routeRefreshGrace = 90 * time.Second

func checkBGPPrefixesForHostSession(frrk8s *corev1.Pod, hostSession v1alpha1.HostSession, prefixes []string, shouldExist bool) {
	exec := executor.ForPod(frrk8s.Namespace, frrk8s.Name, "frr")
	refreshAt := time.Now().Add(routeRefreshGrace)
	refreshed := false
	Eventually(func() error {
		ipv4Routes, ipv6Routes, err := frr.BGPRoutesFor(exec)
		Expect(err).NotTo(HaveOccurred())

		ipv4Prefixes, ipv6Prefixes := infra.SeparateIPFamilies(prefixes)

		checkErr := checkPrefixesForIPFamily(frrk8s, ipv4Prefixes,
			ipfamily.CIDRForFamily(hostSession.LocalCIDRs, ipfamily.IPv4), "IPv4", shouldExist, ipv4Routes)
		if checkErr == nil {
			checkErr = checkPrefixesForIPFamily(frrk8s, ipv6Prefixes,
				ipfamily.CIDRForFamily(hostSession.LocalCIDRs, ipfamily.IPv6), "IPv6", shouldExist, ipv6Routes)
		}

		// FRR 10.7.1 sometimes never advertises VRF-imported routes to a
		// session that was established while their nexthop was still
		// unresolved: the import lands after the session's initial update
		// dump and no further advertisement is ever generated. A route
		// refresh makes the router re-announce its RIB without dropping any
		// session, so fire one when the prefixes are unreasonably late.
		if checkErr != nil && shouldExist && !refreshed && time.Now().After(refreshAt) {
			refreshed = true
			requestRouteRefresh(exec, hostSession)
		}
		return checkErr
	}, 4*time.Minute, time.Second).WithOffset(1).ShouldNot(HaveOccurred())
}

// requestRouteRefresh sends a route refresh to the routers peering with this
// frr-k8s instance: `clear bgp <addr> soft in` makes the remote side run
// bgp_announce_route from its local RIB, recovering sessions whose
// advertisement was lost.
func requestRouteRefresh(exec executor.Executor, hostSession v1alpha1.HostSession) {
	for _, cidr := range hostSession.LocalCIDRs {
		routerIP, err := openperouter.RouterIPFromCIDR(cidr)
		if err != nil {
			fmt.Fprintf(ginkgo.GinkgoWriter, "could not derive the router address from %s: %v\n", cidr, err)
			continue
		}
		if _, err := exec.Exec("vtysh", "-c", fmt.Sprintf("clear bgp %s soft in", routerIP)); err != nil {
			fmt.Fprintf(ginkgo.GinkgoWriter, "route refresh towards %s failed: %v\n", routerIP, err)
		}
	}
}

func checkPrefixesForIPFamily(frrk8s *corev1.Pod, prefixes []string, localCIDR string,
	ipFamily string, shouldExist bool, routes frr.BGPRoutes) error {
	if len(prefixes) == 0 || localCIDR == "" {
		return nil
	}

	vniRouterIP, err := openperouter.RouterIPFromCIDR(localCIDR)
	Expect(err).NotTo(HaveOccurred())

	for _, p := range prefixes {
		routeExists := routes.HaveRoute(p, vniRouterIP)
		if shouldExist && !routeExists {
			return fmt.Errorf("%s prefix %s with nexthop %s not found in routes %v for pod %s", ipFamily, p, vniRouterIP, routes, frrk8s.Name)
		}
		if !shouldExist && routeExists {
			return fmt.Errorf("%s prefix %s with nexthop %s found in routes %v for pod %s", ipFamily, p, vniRouterIP, routes, frrk8s.Name)
		}
	}
	return nil
}
