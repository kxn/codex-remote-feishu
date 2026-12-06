package feishu

import "github.com/kxn/codex-remote-feishu/internal/core/markdown"

type finalReplyFenceRange struct {
	start int
	end   int
}

// Classify the original reply before display conversion. Source coordinates
// preserve container-implied fence endings through slicing and packing.
type finalReplyUnit struct {
	source   string
	prefixes map[int]finalCardSourcePrefix
	fences   []finalReplyFenceRange
	fenced   bool
}

func parseFinalReplyUnit(source string) finalReplyUnit {
	unit := finalReplyUnit{source: source, prefixes: finalCardSourcePrefixes(source)}
	offset := 0
	for _, segment := range markdown.SplitFenceSegments(source) {
		end := offset + len(segment.Text)
		if segment.Fenced {
			unit.fences = append(unit.fences, finalReplyFenceRange{start: offset, end: end})
		}
		offset = end
	}
	return unit
}

func (unit finalReplyUnit) slice(start, end int) finalReplyUnit {
	part := finalReplyUnit{source: unit.source[start:end]}
	for offset, prefix := range unit.prefixes {
		if offset >= start && offset < end && offset+prefix.Remove <= end {
			if part.prefixes == nil {
				part.prefixes = make(map[int]finalCardSourcePrefix)
			}
			part.prefixes[offset-start] = prefix
		}
	}
	for _, fence := range unit.fences {
		if fence.start < end && fence.end > start {
			part.fences = append(part.fences, finalReplyFenceRange{start: max(start, fence.start) - start, end: min(end, fence.end) - start})
		}
	}
	return part
}

func (unit finalReplyUnit) append(other finalReplyUnit) finalReplyUnit {
	combined := finalReplyUnit{source: unit.source + other.source}
	if len(unit.prefixes)+len(other.prefixes) > 0 {
		combined.prefixes = make(map[int]finalCardSourcePrefix, len(unit.prefixes)+len(other.prefixes))
		for offset, prefix := range unit.prefixes {
			combined.prefixes[offset] = prefix
		}
		for offset, prefix := range other.prefixes {
			combined.prefixes[len(unit.source)+offset] = prefix
		}
	}
	combined.fences = append(combined.fences, unit.fences...)
	for _, fence := range other.fences {
		combined.fences = append(combined.fences, finalReplyFenceRange{start: len(unit.source) + fence.start, end: len(unit.source) + fence.end})
	}
	return combined
}

func (unit finalReplyUnit) segments() []finalReplyUnit {
	if unit.fenced || len(unit.fences) == 0 {
		return []finalReplyUnit{unit}
	}
	var segments []finalReplyUnit
	offset := 0
	for _, fence := range unit.fences {
		if fence.start > offset {
			segments = append(segments, unit.slice(offset, fence.start))
		}
		part := unit.slice(fence.start, fence.end)
		part.fenced = true
		segments = append(segments, part)
		offset = fence.end
	}
	if offset < len(unit.source) {
		segments = append(segments, unit.slice(offset, len(unit.source)))
	}
	return segments
}
