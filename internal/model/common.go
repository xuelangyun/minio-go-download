package model

// ApiResponse 统一 HTTP JSON 响应包装器。
type ApiResponse[T any] struct {
	Code    int    `json:"code"`    // 0 表示成功，非 0 表示业务错误码
	Message string `json:"message"` // 中文提示信息
	Data    T      `json:"data"`    // 强类型业务载荷
}

// PageResult 通用分页查询响应结构。
type PageResult[T any] struct {
	Items    []T   `json:"items"`     // 当前页记录切片
	Total    int64 `json:"total"`     // 满足条件的总记录数
	Page     int   `json:"page"`      // 当前页码（从 1 开始）
	PageSize int   `json:"page_size"` // 每页条数
}

// EmptyResult 无数据载荷时的空响应结构体。
type EmptyResult struct{}

// SystemShutdownRequest 安全退出请求参数（空请求体向后兼容，默认等待在途 Episode 落盘后再退出）。
type SystemShutdownRequest struct {
	// DrainInFlight 为 true（默认）时停止派发新任务，等待正在下载的在途 Episode 落盘提交后再退出；
	// 为 false 时立即中止在途写入并清理 .staging 后退出。
	DrainInFlight *bool `json:"drain_in_flight,omitempty"`
	// ForceAbortNow 为 true 时，在已处于安全退出收尾阶段时强制立刻中止剩余在途写入并退出。
	ForceAbortNow bool `json:"force_abort_now,omitempty"`
	// DrainTimeoutSec 最长等待在途收尾秒数（<=0 默认 180 秒；超时后自动转为强制中止防无限卡死）。
	DrainTimeoutSec int `json:"drain_timeout_sec,omitempty"`
}

// SystemShutdownResult 安全退出请求响应结构。
type SystemShutdownResult struct {
	Accepted            bool   `json:"accepted"`                // 是否已受理安全退出请求
	AlreadyShuttingDown bool   `json:"already_shutting_down"`   // 是否已在优雅停机流程中
	DrainInFlight       bool   `json:"drain_in_flight"`         // 当前退出模式是否为等待在途落盘
	ForceAborted        bool   `json:"force_aborted,omitempty"` // 本次请求是否已触发从等待切换为立即中止
	ActiveRunsCount     int    `json:"active_runs_count"`       // 触发时活跃下载批次数
	InFlightItems       int    `json:"in_flight_items"`         // 触发时正在下载的在途 Episode 条数
	HasActiveCheck      bool   `json:"has_active_check"`        // 触发时是否存在运行中的核查任务
	Message             string `json:"message"`                 // 中文状态说明
}

// OkResponse 构造成功的统一 API 响应。
func OkResponse[T any](data T) ApiResponse[T] {
	return ApiResponse[T]{
		Code:    0,
		Message: "ok",
		Data:    data,
	}
}

// ErrResponse 构造失败的统一 API 响应。
func ErrResponse(code int, msg string) ApiResponse[EmptyResult] {
	return ApiResponse[EmptyResult]{
		Code:    code,
		Message: msg,
		Data:    EmptyResult{},
	}
}
