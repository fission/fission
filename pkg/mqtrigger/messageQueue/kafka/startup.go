// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package kafka

import (
	"errors"
	"fmt"

	"github.com/IBM/sarama"
)

// NewConsumerGroupFromClient leaves the client open. Keep one client for
// group membership, offset lookup and shutdown, including startup failures.
type subscriptionGroup struct {
	sarama.ConsumerGroup
	client sarama.Client
}

func (g subscriptionGroup) Close() error {
	err := g.ConsumerGroup.Close()
	if g.client != nil {
		err = errors.Join(err, g.client.Close())
	}
	return err
}

type groupOffsets struct {
	client sarama.Client
	group  string
}

func (g groupOffsets) fetch(claims map[string][]int32) (*sarama.OffsetFetchResponse, error) {
	broker, err := g.client.Coordinator(g.group)
	if err != nil {
		return nil, err
	}
	return broker.FetchOffset(sarama.NewOffsetFetchRequest(g.client.Config().Version, g.group, claims))
}

func (g groupOffsets) newest(topic string, partition int32) (int64, error) {
	return g.client.GetOffset(topic, partition, sarama.OffsetNewest)
}

type offsetSource interface {
	fetch(map[string][]int32) (*sarama.OffsetFetchResponse, error)
	newest(string, int32) (int64, error)
}

func committed(response *sarama.OffsetFetchResponse, topic string, partition int32) (int64, error) {
	if err := response.GroupError(); err != sarama.ErrNoError {
		return 0, err
	}
	block := response.GetBlock(topic, partition)
	if block == nil {
		return 0, sarama.ErrIncompleteResponse
	}
	if block.Err != sarama.ErrNoError {
		return 0, block.Err
	}
	return block.Offset, nil
}

// During Setup Sarama has created offset managers but no claim is reading.
// Pin only uninitialized partitions to the current end. Otherwise restarting
// an idle subscription would resolve OffsetNewest again and skip offline work.
func pinStartingOffsets(session sarama.ConsumerGroupSession, source offsetSource) error {
	if err := session.Context().Err(); err != nil {
		return err
	}
	claims := session.Claims()
	before, err := source.fetch(claims)
	if err != nil {
		return err
	}
	type position struct {
		topic     string
		partition int32
		offset    int64
	}
	var starts []position
	for topic, partitions := range claims {
		for _, partition := range partitions {
			if err := session.Context().Err(); err != nil {
				return err
			}
			current, err := committed(before, topic, partition)
			if err != nil {
				return fmt.Errorf("offset for %s/%d: %w", topic, partition, err)
			}
			if current >= 0 {
				continue
			}
			if current != sarama.OffsetNewest {
				return fmt.Errorf("invalid committed offset %d for %s/%d", current, topic, partition)
			}
			end, err := source.newest(topic, partition)
			if err != nil {
				return fmt.Errorf("end of %s/%d: %w", topic, partition, err)
			}
			if end < 0 {
				return fmt.Errorf("invalid end offset %d for %s/%d", end, topic, partition)
			}
			starts = append(starts, position{topic, partition, end})
		}
	}
	if len(starts) == 0 {
		return session.Context().Err()
	}
	if err := session.Context().Err(); err != nil {
		return err
	}
	for _, start := range starts {
		session.MarkOffset(start.topic, start.partition, start.offset, "")
	}
	// Commit reports failures asynchronously. Verify the broker's durable
	// offsets before any claim can signal readiness.
	session.Commit()
	if err := session.Context().Err(); err != nil {
		return err
	}
	after, err := source.fetch(claims)
	if err != nil {
		return err
	}
	for _, start := range starts {
		got, err := committed(after, start.topic, start.partition)
		if err != nil {
			return fmt.Errorf("verify %s/%d: %w", start.topic, start.partition, err)
		}
		if got != start.offset {
			return fmt.Errorf("unconfirmed offset for %s/%d: committed %d, expected %d", start.topic, start.partition, got, start.offset)
		}
	}
	return session.Context().Err()
}
