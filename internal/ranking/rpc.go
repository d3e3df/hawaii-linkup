package ranking

import (
	"context"
	"fmt"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	rankingv1 "hawaii-linkup/api/ranking/v1"
)

type Server struct {
	rankingv1.UnimplementedRankingServer
}

func (Server) Rank(ctx context.Context, request *rankingv1.RankRequest) (*rankingv1.RankResponse, error) {
	candidates := request.GetCandidates()
	if len(candidates) > MaxCandidates {
		return nil, status.Errorf(codes.InvalidArgument, "at most %d candidates", MaxCandidates)
	}
	seen := make(map[string]bool, len(candidates))
	features := make([]Feature, len(candidates))
	for index, candidate := range candidates {
		id := candidate.GetId()
		if id == "" || seen[id] {
			return nil, status.Error(codes.InvalidArgument, "candidate IDs must be nonempty and unique")
		}
		seen[id] = true
		feature := Feature{ID: id, SharedInterests: candidate.GetSharedInterests(), SameCity: candidate.GetSameCity()}
		if signal := candidate.GetCitySignal(); signal != nil {
			activity := signal.GetActivity()
			feature.CityActivity = &activity
		}
		features[index] = feature
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	return &rankingv1.RankResponse{Ids: Order(features)}, nil
}

type Client struct {
	conn *grpc.ClientConn
	rpc  rankingv1.RankingClient
}

func NewClient(address string) (*Client, error) {
	conn, err := grpc.NewClient(address,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDisableRetry(),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(MaxWireBytes), grpc.MaxCallSendMsgSize(MaxWireBytes)),
	)
	if err != nil {
		return nil, fmt.Errorf("create ranking client: %w", err)
	}
	return &Client{conn: conn, rpc: rankingv1.NewRankingClient(conn)}, nil
}

func (c *Client) Rank(ctx context.Context, features []Feature) ([]string, error) {
	candidates := make([]*rankingv1.Candidate, len(features))
	for index, feature := range features {
		candidate := &rankingv1.Candidate{
			Id: feature.ID, SharedInterests: feature.SharedInterests, SameCity: feature.SameCity,
		}
		if feature.CityActivity != nil {
			candidate.CitySignal = &rankingv1.CitySignal{Activity: *feature.CityActivity}
		}
		candidates[index] = candidate
	}
	response, err := c.rpc.Rank(ctx, &rankingv1.RankRequest{Candidates: candidates})
	if err != nil {
		return nil, fmt.Errorf("call ranking: %w", err)
	}
	return response.GetIds(), nil
}

func (c *Client) Close() error {
	return c.conn.Close()
}
