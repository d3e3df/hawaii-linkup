package ranking

import (
	"context"
	"net"
	"reflect"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	rankingv1 "hawaii-linkup/api/ranking/v1"
)

func TestRankThroughGRPC(t *testing.T) {
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	rankingv1.RegisterRankingServer(server, Server{})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	conn, err := grpc.NewClient("passthrough:///ranking",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client := &Client{conn: conn, rpc: rankingv1.NewRankingClient(conn)}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	score := uint32(19)
	features := []Feature{
		{ID: "u12", SharedInterests: 2},
		{ID: "u11", SharedInterests: 2},
		{ID: "u15", SharedInterests: 2, CityActivity: &score},
		{ID: "u14", SharedInterests: 2, SameCity: true},
		{ID: "u13", SharedInterests: 3},
	}
	ids, err := client.Rank(ctx, features)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"u13", "u14", "u15", "u11", "u12"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("order = %v, want %v", ids, want)
	}
	if features[0].ID != "u12" {
		t.Fatal("input order changed")
	}
	cases := map[string][]Feature{
		"duplicate": {{ID: "u1"}, {ID: "u1"}},
		"empty ID":  {{ID: ""}},
		"oversize":  make([]Feature, MaxCandidates+1),
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := client.Rank(ctx, input)
			if status.Code(err) != codes.InvalidArgument {
				t.Fatalf("Rank error = %v", err)
			}
		})
	}
}
