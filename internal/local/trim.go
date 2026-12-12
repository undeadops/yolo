package local

import (
	"encoding/json"

	"charm.land/fantasy"
)

const bytesPerToken = 4

// EstimateTokens is a rough size estimate: JSON bytes divided by four. It
// errs high for code and low for CJK text, which is fine for a safety margin.
func EstimateTokens(msgs []fantasy.Message) int {
	total := 0
	for _, m := range msgs {
		body, err := json.Marshal(withoutImageData(m))
		if err != nil {
			continue
		}
		total += len(body)/bytesPerToken + imageTokens*countImages(m)
	}
	return total
}

// imageTokens is a flat charge per image: providers bill by pixels, and a
// full-size screenshot costs roughly this much. The raw bytes are not counted,
// since base64 would make one image look like hundreds of thousands of tokens.
const imageTokens = 1500

func countImages(m fantasy.Message) int {
	n := 0
	for _, part := range m.Content {
		if _, ok := part.(fantasy.FilePart); ok {
			n++
		}
	}
	return n
}

func withoutImageData(m fantasy.Message) fantasy.Message {
	if countImages(m) == 0 {
		return m
	}
	parts := make([]fantasy.MessagePart, len(m.Content))
	for i, part := range m.Content {
		if fp, ok := part.(fantasy.FilePart); ok {
			fp.Data = nil
			part = fp
		}
		parts[i] = part
	}
	m.Content = parts
	return m
}

// TrimHistory drops the oldest turns until msgs fits budget tokens, dropping
// everything if even the newest turn does not fit (the caller's new prompt is
// the live turn). It cuts only where a user message starts, so tool calls
// never lose their results. It returns the kept messages and how many were
// dropped.
func TrimHistory(msgs []fantasy.Message, budget int) ([]fantasy.Message, int) {
	for _, start := range turnStarts(msgs) {
		if EstimateTokens(msgs[start:]) <= budget {
			return msgs[start:], start
		}
	}
	return nil, len(msgs)
}

// turnStarts returns the index of each message that begins a user turn.
func turnStarts(msgs []fantasy.Message) []int {
	var starts []int
	for i, m := range msgs {
		if m.Role != fantasy.MessageRoleUser {
			continue
		}
		for _, part := range m.Content {
			if _, ok := part.(fantasy.TextPart); ok {
				starts = append(starts, i)
				break
			}
		}
	}
	return starts
}
