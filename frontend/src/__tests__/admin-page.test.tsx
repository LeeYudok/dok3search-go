import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { AdminPage } from '../admin-page'
import * as api from '../api'

function jsonResponse(payload: unknown, status = 200) {
  return new Response(JSON.stringify(payload), {
    status,
    headers: { 'content-type': 'application/json' },
  })
}

describe('AdminPage', () => {
  beforeEach(() => {
    window.sessionStorage.clear()
  })

  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('renders sources, opens add-source form, and triggers analyzer', async () => {
    vi.spyOn(api, 'fetchSources').mockResolvedValue({
      sources: [
        {
          sourceId: 'local-markdown',
          label: 'Local Markdown',
          path: '/app/knowledge',
          kind: 'local_dir',
          defaultCategory: 'guide',
          defaultTag: 'docs',
          managedByEnv: true,
          createdAtMs: 1000,
          documentCount: 2035,
        },
      ],
    })
    vi.spyOn(api, 'fetchIndexJobs').mockResolvedValue({
      jobs: [],
      activeGeneration: 'gen-1',
      activeEpoch: 1,
    })
    vi.spyOn(api, 'analyzeSearchText').mockResolvedValue({
      profile: 'nori-mixed',
      analyzerVersion: 1,
      normalizedQueryTerms: ['테스트'],
      terms: ['테스트'],
      charNgrams: ['테스', '스트'],
    })

    render(<AdminPage initialTab="sources" />)
    await waitFor(() => {
      expect(screen.getByText('Local Markdown')).toBeInTheDocument()
    })

    fireEvent.click(screen.getByRole('button', { name: '새 소스 등록' }))
    expect(screen.getByLabelText(/소스 ID/)).toBeInTheDocument()

    fireEvent.click(screen.getByRole('link', { name: '분석기 실험' }))
    fireEvent.click(screen.getByRole('button', { name: '분석 실행' }))
    await waitFor(() => {
      expect(screen.getByText('nori-mixed')).toBeInTheDocument()
    })
  })

  it('shows 403 forbidden alert when admin API is disabled', async () => {
    vi.spyOn(api, 'fetchSources').mockRejectedValue(new api.ApiRequestError('forbidden', 403, 'FORBIDDEN'))
    vi.spyOn(api, 'fetchIndexJobs').mockRejectedValue(new api.ApiRequestError('forbidden', 403, 'FORBIDDEN'))

    render(<AdminPage initialTab="jobs" />)
    await waitFor(() => {
      expect(screen.getByRole('alert')).toHaveTextContent('DOK3_ADMIN_TOKEN')
      expect(screen.getByRole('alert')).toHaveTextContent('DOK3_ENABLE_ADMIN=true')
    })
  })

  it('shows a password form on 401 and sends the token after submit', async () => {
    const token = 'secret-admin-token'
    const fetchMock = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const headers = new Headers(init?.headers)
      if (headers.get('X-Admin-Token') !== token) {
        return Promise.resolve(jsonResponse({ error: { code: 'admin_token_required', message: 'admin token required' } }, 401))
      }
      if (url === '/api/v1/sources') {
        return Promise.resolve(
          jsonResponse({
            sources: [
              {
                source_id: 'local-markdown',
                label: 'Local Markdown',
                path: '/app/knowledge',
                kind: 'local_dir',
                default_category: 'guide',
                default_tag: 'docs',
                managed_by_env: true,
                created_at_ms: 1000,
                document_count: 10,
              },
            ],
          }),
        )
      }
      if (url === '/api/v1/index/jobs') {
        return Promise.resolve(jsonResponse({ jobs: [], active_epoch: 1 }))
      }
      return Promise.reject(new Error('unexpected request ' + url))
    })
    vi.stubGlobal('fetch', fetchMock)

    render(<AdminPage initialTab="sources" />)
    const input = await screen.findByLabelText('관리자 토큰')
    expect(input).toHaveAttribute('type', 'password')
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()

    fireEvent.change(input, { target: { value: token } })
    fireEvent.click(screen.getByRole('button', { name: '확인' }))
    await waitFor(() => {
      expect(screen.getByText('Local Markdown')).toBeInTheDocument()
    })
    expect(api.getAdminToken()).toBe(token)
    expect(window.location.href).not.toContain(token)
    expect(
      fetchMock.mock.calls.some(([, init]) => new Headers(init?.headers).get('X-Admin-Token') === token),
    ).toBe(true)
  })

  it('clears a rejected stored token and shows a message', async () => {
    api.setAdminToken('stale-token')
    vi.spyOn(api, 'fetchSources').mockRejectedValue(new api.ApiRequestError('invalid', 401, 'invalid_admin_token'))
    vi.spyOn(api, 'fetchIndexJobs').mockRejectedValue(new api.ApiRequestError('invalid', 401, 'invalid_admin_token'))

    render(<AdminPage initialTab="sources" />)
    await waitFor(() => {
      expect(screen.getByText('토큰이 맞지 않습니다.')).toBeInTheDocument()
    })
    expect(api.getAdminToken()).toBe('')
    expect(screen.getByLabelText('관리자 토큰')).toBeInTheDocument()
  })

  it('offers a clear-token button when a token is stored', async () => {
    api.setAdminToken('stored-token')
    vi.spyOn(api, 'fetchSources').mockResolvedValue({ sources: [] })
    vi.spyOn(api, 'fetchIndexJobs').mockResolvedValue({ jobs: [], activeEpoch: 1 })

    render(<AdminPage initialTab="sources" />)
    await waitFor(() => {
      expect(screen.getByRole('button', { name: '토큰 지우기' })).toBeInTheDocument()
    })
    fireEvent.click(screen.getByRole('button', { name: '토큰 지우기' }))
    await waitFor(() => {
      expect(api.getAdminToken()).toBe('')
    })
  })
})
