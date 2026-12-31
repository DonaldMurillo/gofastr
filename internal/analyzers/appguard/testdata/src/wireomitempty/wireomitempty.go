package wireomitempty

type BadStage struct {
	StageIndex int `json:"stage_index,omitempty"` // want "silently drop valid 0 values"
	SortOrder  int `json:"sort_order,omitempty"`  // want "silently drop valid 0 values"
	ExitCode   int `json:"exit_code,omitzero"`    // want "silently drop valid 0 values"
}

type GoodStage struct {
	StageIndex int    `json:"stage_index"`
	SortOrder  *int   `json:"sort_order,omitempty"`
	Count      int    `json:"count,omitempty"`
	Name       string `json:"name,omitempty"`
}
