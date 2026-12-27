package redistest

import (
	"context"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/testutils/containers"

	"github.com/redis/go-redis/v9"
	"github.com/shoenig/test/must"
	testwait "github.com/shoenig/test/wait"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// lastSlot is the highest hash slot a cluster has.
const lastSlot = 16383

// clusterPorts are the ports the two nodes listen on inside the container.
var clusterPorts = []string{"6379", "6380"}

// StartCluster brings up a Redis Cluster of two masters, each owning half of the
// hash slots, and returns their addresses. A client that treats either one as a
// single-node server gets MOVED for half of all keys.
//
// Both nodes run in one container, which is what lets them reach one another at
// an address of the container's while announcing one the test can reach. The gate
// and cleanup are Start's.
func StartCluster(tb testing.TB) []string {
	tb.Helper()

	addresses := make([]string, len(clusterPorts))

	containers.Run(tb, runCluster, func(ctx context.Context, container testcontainers.Container) {
		nodes := make([]*redis.Client, len(clusterPorts))

		first, err := container.PortEndpoint(ctx, "6379/tcp", "")
		must.NoError(tb, err)

		second, err := container.PortEndpoint(ctx, "6380/tcp", "")
		must.NoError(tb, err)

		for i, endpoint := range []string{first, second} {
			address, addressErr := ipv4Address(ctx, endpoint)
			must.NoError(tb, addressErr)

			addresses[i] = address
			nodes[i] = redis.NewClient(&redis.Options{Addr: address})
			tb.Cleanup(func() {
				if closeErr := nodes[i].Close(); closeErr != nil {
					tb.Logf("redistest: closing cluster client: %v", closeErr)
				}
			})

			host, announced, splitErr := net.SplitHostPort(address)
			must.NoError(tb, splitErr)

			for name, value := range map[string]string{
				"cluster-announce-hostname":       host,
				"cluster-announce-port":           announced,
				"cluster-announce-bus-port":       "1" + clusterPorts[i],
				"cluster-preferred-endpoint-type": "hostname",
			} {
				must.NoError(tb, nodes[i].ConfigSet(ctx, name, value).Err())
			}
		}

		must.NoError(tb, nodes[0].ClusterAddSlotsRange(ctx, 0, lastSlot/2).Err())
		must.NoError(tb, nodes[1].ClusterAddSlotsRange(ctx, lastSlot/2+1, lastSlot).Err())
		must.NoError(tb, nodes[0].Do(ctx, "CLUSTER", "MEET", "127.0.0.1", clusterPorts[1], "1"+clusterPorts[1]).Err())

		must.Wait(tb, testwait.InitialSuccess(
			testwait.ErrorFunc(func() error {
				for _, node := range nodes {
					if readyErr := clusterReady(ctx, node, addresses); readyErr != nil {
						return readyErr
					}
				}

				return nil
			}),
			testwait.Timeout(30*time.Second),
			testwait.Gap(100*time.Millisecond),
		))
	})

	return addresses
}

// runCluster starts the container. The nodes do not know of one another yet.
func runCluster(ctx context.Context) (testcontainers.Container, error) {
	command := func(port string) string {
		return "redis-server --cluster-enabled yes --save '' --port " + port + " --cluster-config-file nodes-" + port + ".conf"
	}

	return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		Started:      true,
		Image:        DefaultImage,
		ExposedPorts: []string{clusterPorts[0] + "/tcp", clusterPorts[1] + "/tcp"},
		Cmd:          []string{"sh", "-c", command(clusterPorts[1]) + " & exec " + command(clusterPorts[0])},
		WaitingFor: wait.ForAll(
			wait.ForListeningPort("6379/tcp"),
			wait.ForListeningPort("6380/tcp"),
			wait.ForLog("Ready to accept connections").WithOccurrence(len(clusterPorts)),
		).WithDeadline(2 * time.Minute),
	})
}

// ipv4Address resolves endpoint's host. A hostname may also resolve to IPv6, where
// the container's port can be mapped to a different one than the node announces.
func ipv4Address(ctx context.Context, endpoint string) (string, error) {
	host, mapped, err := net.SplitHostPort(endpoint)
	if err != nil {
		return "", err
	}

	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", host)
	if err != nil {
		return "", err
	}

	return net.JoinHostPort(ips[0].String(), mapped), nil
}

// clusterReady reports whether node serves, and tells clients about, a master at
// every one of addresses.
func clusterReady(ctx context.Context, node *redis.Client, addresses []string) error {
	info, err := node.ClusterInfo(ctx).Result()
	if err != nil {
		return err
	}

	if !strings.Contains(info, "cluster_state:ok") {
		return platformerrors.New("cluster is not up yet")
	}

	slots, err := node.ClusterSlots(ctx).Result() //nolint:staticcheck // CLUSTER SLOTS is what go-redis' cluster client goes by
	if err != nil {
		return err
	}

	announced := map[string]bool{}
	for i := range slots {
		for j := range slots[i].Nodes {
			announced[slots[i].Nodes[j].Addr] = true
		}
	}

	for i, address := range addresses {
		if !announced[address] {
			return platformerrors.Newf("node %s is not announced yet", strconv.Itoa(i))
		}
	}

	return nil
}
