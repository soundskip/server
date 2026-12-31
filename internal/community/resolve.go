package community

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"
	"soundskip/server/internal/v1"
)

type evidence struct {
	actor    string
	document annotation
	blocked  bool
}
type candidate struct {
	segment      breakSegment
	contributors map[string]bool
	blocked      bool
}

func resolve(ctx context.Context, tx pgx.Tx, key string) ([]byte, error) {
	rows, err := tx.Query(ctx, `SELECT o.contributor_id,o.document,
 EXISTS(SELECT 1 FROM ss_votes v JOIN ss_contributors c ON c.id=v.contributor_id WHERE v.observation_id=o.id AND v.value=-1 AND c.trusted AND NOT c.disabled)
 OR EXISTS(SELECT 1 FROM ss_reports r JOIN ss_contributors c ON c.id=r.contributor_id WHERE r.observation_id=o.id AND NOT r.dismissed AND c.trusted AND NOT c.disabled)
 FROM ss_observations o JOIN ss_contributors c ON c.id=o.contributor_id
 WHERE o.episode_key=$1 AND NOT o.hidden AND c.trusted AND NOT c.disabled ORDER BY o.created_at,o.id`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var observations []evidence
	for rows.Next() {
		var e evidence
		var raw []byte
		if err := rows.Scan(&e.actor, &raw, &e.blocked); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &e.document); err != nil {
			return nil, err
		}
		observations = append(observations, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return resolveEvidence(key, observations)
}
func resolveEvidence(key string, observations []evidence) ([]byte, error) {
	byAnchor := map[string]*candidate{}
	var ordered []*candidate
	for _, e := range observations {
		for _, s := range e.document.Segments {
			// Reference times belong to one rendition, not to the break's identity.
			identity := s.Algorithm + ":" + s.Before + ":" + s.After
			c := byAnchor[identity]
			if c == nil {
				c = &candidate{segment: s, contributors: map[string]bool{}}
				byAnchor[identity] = c
				ordered = append(ordered, c)
			}
			c.contributors[e.actor] = true
			c.blocked = c.blocked || e.blocked
		}
	}
	if len(ordered) > 256 {
		return nil, nil
	}
	for i, a := range ordered {
		for _, b := range ordered[i+1:] {
			if sharesAnchor(a.segment, b.segment) || a.segment.StartMs < b.segment.EndMs && b.segment.StartMs < a.segment.EndMs {
				a.blocked = true
				b.blocked = true
			}
		}
	}
	output := annotation{Version: 1, EpisodeKey: key, Segments: []breakSegment{}}
	var algorithm string
	for _, c := range ordered {
		if c.blocked || len(c.contributors) < 2 {
			continue
		}
		if algorithm != "" && algorithm != c.segment.Algorithm {
			return nil, nil
		}
		algorithm = c.segment.Algorithm
		output.Segments = append(output.Segments, c.segment)
	}
	if len(output.Segments) == 0 {
		return nil, nil
	}
	sort.Slice(output.Segments, func(i, j int) bool { return output.Segments[i].StartMs < output.Segments[j].StartMs })
	data, err := json.Marshal(output)
	if err != nil {
		return nil, err
	}
	if _, err := v1.Validate(data); err != nil {
		return nil, fmt.Errorf("resolved publication invalid: %w", err)
	}
	return append(data, '\n'), nil
}
func sharesAnchor(a, b breakSegment) bool {
	return a.Before == b.Before || a.Before == b.After || a.After == b.Before || a.After == b.After
}
