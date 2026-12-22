package kafka

import (
	"context"
	"errors"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kmsg"
)

type requestClient interface {
	Request(context.Context, kmsg.Request) (kmsg.Response, error)
	Close()
}

// verifyStartable requires the topic metadata and no active group member. A missing or
// out-of-range committed position is valid: the consumer starts from the earliest offset.
func verifyStartable(ctx context.Context, client requestClient, topic string, group string) error {
	if _, err := readTopicPartitions(ctx, client, topic); err != nil {
		return err
	}
	return requireInactiveGroup(ctx, client, group)
}

func readTopicPartitions(
	ctx context.Context,
	client requestClient,
	topic string,
) ([]int32, error) {
	request := kmsg.NewPtrMetadataRequest()
	request.AllowAutoTopicCreation = false
	request.Topics = []kmsg.MetadataRequestTopic{{Topic: kmsg.StringPtr(topic)}}
	response, err := client.Request(ctx, request)
	metadata, ok := response.(*kmsg.MetadataResponse)
	if err != nil || !ok || metadata == nil || len(metadata.Topics) != 1 ||
		metadata.Topics[0].Topic == nil || *metadata.Topics[0].Topic != topic ||
		metadata.Topics[0].ErrorCode != 0 || metadata.Topics[0].IsInternal ||
		len(metadata.Topics[0].Partitions) == 0 {
		return nil, errors.New("preflight Document registration worker: topic unavailable")
	}
	partitions := make([]int32, 0, len(metadata.Topics[0].Partitions))
	seen := make(map[int32]struct{}, len(metadata.Topics[0].Partitions))
	for _, partition := range metadata.Topics[0].Partitions {
		if partition.ErrorCode != 0 || partition.Leader < 0 {
			return nil, errors.New(
				"preflight Document registration worker: partition unavailable",
			)
		}
		if _, duplicate := seen[partition.Partition]; duplicate {
			return nil, errors.New(
				"preflight Document registration worker: duplicate partition",
			)
		}
		seen[partition.Partition] = struct{}{}
		partitions = append(partitions, partition.Partition)
	}
	return partitions, nil
}

func requireInactiveGroup(ctx context.Context, client requestClient, group string) error {
	for {
		err := describeInactiveGroup(ctx, client, group)
		if !errors.Is(err, errCoordinatorUnavailable) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(coordinatorRetry):
		}
	}
}

// describeInactiveGroup reports a retriable coordinator error, such as a new cluster that has not
// created its offsets topic yet, separately from a group that is not inactive.
func describeInactiveGroup(ctx context.Context, client requestClient, group string) error {
	request := kmsg.NewPtrDescribeGroupsRequest()
	request.Groups = []string{group}
	response, err := client.Request(ctx, request)
	if err != nil && kerr.IsRetriable(err) {
		return errCoordinatorUnavailable
	}
	described, ok := response.(*kmsg.DescribeGroupsResponse)
	if err != nil || !ok || described == nil || len(described.Groups) != 1 ||
		described.Groups[0].Group != group {
		return errors.New("preflight Document registration worker: group is not inactive")
	}
	code := described.Groups[0].ErrorCode
	// A group that does not exist yet has no member; the consumer creates it on first join.
	if code == kerr.GroupIDNotFound.Code {
		return nil
	}
	if code != 0 && kerr.IsRetriable(kerr.ErrorForCode(code)) {
		return errCoordinatorUnavailable
	}
	if code != 0 || len(described.Groups[0].Members) != 0 {
		return errors.New("preflight Document registration worker: group is not inactive")
	}
	return nil
}
