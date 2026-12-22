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
