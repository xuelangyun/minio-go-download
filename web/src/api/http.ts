import type { ApiResponse } from '../types/common';

const API_BASE = '/api/v1';

/** 标识由调用方主动 AbortSignal 取消的请求错误（区别于超时错误） */
export class RequestCancelledError extends Error {
  constructor(message = '请求已取消') {
    super(message);
    this.name = 'RequestCancelledError';
  }
}

/** 判断错误是否属于调用方主动取消 */
export function isRequestCancelledError(err: unknown): boolean {
  return err instanceof RequestCancelledError || (err instanceof DOMException && err.name === 'AbortError');
}

/** 统一强类型 HTTP 请求封装，自动解包 ApiResponse 并支持外部 AbortSignal 与超时联动取消 */
export async function requestJson<TResp, TBody = undefined>(
  path: string,
  method: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE',
  body?: TBody,
  timeoutMs = 60000,
  externalSignal?: AbortSignal,
): Promise<TResp> {
  if (externalSignal?.aborted) {
    throw new RequestCancelledError();
  }
  const controller = new AbortController();
  let cancelledByCaller = false;
  const onExternalAbort = () => {
    cancelledByCaller = true;
    controller.abort();
  };
  externalSignal?.addEventListener('abort', onExternalAbort, { once: true });
  const timer = window.setTimeout(() => controller.abort(), timeoutMs);

  try {
    const init: RequestInit = {
      method,
      signal: controller.signal,
      headers: {
        'Content-Type': 'application/json',
      },
    };
    if (body !== undefined) {
      init.body = JSON.stringify(body);
    }

    const resp = await fetch(`${API_BASE}${path}`, init);
    const rawText = await resp.text();
    let parsed: ApiResponse<TResp> | null = null;
    if (rawText) {
      try {
        parsed = JSON.parse(rawText) as ApiResponse<TResp>;
      } catch {
        // 网关或代理返回非 JSON 响应体时保留状态码错误提示
      }
    }
    if (!resp.ok) {
      throw new Error(parsed?.message || `请求失败 (HTTP ${resp.status})`);
    }
    if (!parsed || parsed.code !== 0) {
      throw new Error(parsed?.message || '服务端返回格式异常');
    }
    return parsed.data;
  } catch (err) {
    if (cancelledByCaller || externalSignal?.aborted) {
      throw new RequestCancelledError();
    }
    if (err instanceof DOMException && err.name === 'AbortError') {
      throw new Error('请求超时，请检查后端或网络连通性');
    }
    if (err instanceof Error) {
      throw err;
    }
    throw new Error('未知网络错误');
  } finally {
    window.clearTimeout(timer);
    externalSignal?.removeEventListener('abort', onExternalAbort);
  }
}
