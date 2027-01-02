package semantic

func mmr(qv []float32, hits []Hit, lambda float64, k int) []Hit {
	if k <= 0 || len(hits) == 0 {
		return nil
	}
	k = min(k, len(hits))
	if lambda <= 0 {
		out := make([]Hit, k)
		copy(out, hits[:k])
		return out
	}
	lambda = min(lambda, 1)

	relevance := mmrRelevance(qv, hits)
	picked := make([]bool, len(hits))
	maxSim := make([]float64, len(hits))
	hasSim := make([]bool, len(hits))
	out := make([]Hit, 0, k)
	for step := 0; step < k; step++ {
		bestIdx, bestScore := pickBestMMR(picked, relevance, maxSim, lambda)
		if bestIdx < 0 {
			break
		}
		picked[bestIdx] = true
		h := hits[bestIdx]
		h.Score = bestScore
		h.Reason = "mmr"
		out = append(out, h)
		if step+1 < k && h.Chunk.Vec != nil {
			updateMMRMaxSim(hits, picked, maxSim, hasSim, h.Chunk.Vec)
		}
	}
	return out
}

func mmrRelevance(qv []float32, hits []Hit) []float64 {
	relevance := make([]float64, len(hits))
	for i := range hits {
		if hits[i].Chunk.Vec != nil {
			relevance[i] = float64(dot(qv, hits[i].Chunk.Vec))
		} else {
			relevance[i] = hits[i].Score
		}
	}
	return relevance
}

func pickBestMMR(picked []bool, relevance, maxSim []float64, lambda float64) (int, float64) {
	bestIdx := -1
	bestScore := -1.0e18
	for i := range picked {
		if picked[i] {
			continue
		}
		score := (1-lambda)*relevance[i] - lambda*maxSim[i]
		if score > bestScore {
			bestScore = score
			bestIdx = i
		}
	}
	return bestIdx, bestScore
}

func updateMMRMaxSim(hits []Hit, picked []bool, maxSim []float64, hasSim []bool, lastVec []float32) {
	for i := range hits {
		if picked[i] || hits[i].Chunk.Vec == nil {
			continue
		}
		sim := float64(dot(hits[i].Chunk.Vec, lastVec))
		if !hasSim[i] || sim > maxSim[i] {
			maxSim[i] = sim
			hasSim[i] = true
		}
	}
}
