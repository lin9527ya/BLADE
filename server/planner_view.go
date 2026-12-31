package server

// plannerBoundedView 决定 planner 每轮预取与 graph_overview 默认返回的是
// 有界黑板视图（true）还是完整态势（false，默认，对齐 ARTEX，旧分支由 ColdGraph 自动折叠）。
func (s *Server) plannerBoundedView() bool {
	if s.m == nil || s.m.pg == nil {
		return false
	}
	return s.m.pg.GetBool(settingPlannerBoundedView, false)
}
