import type { ApiResponse } from '../types/common';

const API_BASE = '/api/v1';

/** 统一强类型 HTTP 请求封装，自动解包 ApiResponse 并抛出中文错误消息 */
export async function requestJson<TResp, TBody = undefined>(
  path: string,
  method: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE',
  body?: TBody,
  timeoutMs = 60000,
): Promise<TResp> {
  const controller = new AbortController();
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
    const parsed = (await resp.json()) as ApiResponse<TResp>;
    if (!resp.ok || parsed.code !== 0) {
      throw new Error(parsed.message || `请求失败 (${resp.status})`);
    }
    return parsed.data;
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') {
      throw new Error('请求超时，请检查后端或网络连通性');
    }
    if (err instanceof Error) {
      throw err;
    }
    throw new Error('未知网络错误');
  } finally {
    window.clearTimeout(timer);
  }
}
