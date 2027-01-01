import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { api, errorText } from './api';
import type { Comment } from './types';
import { toast } from './ui';

export type CommentPageResponse = {
  items: Comment[];
  next_cursor?: string;
  has_more?: boolean;
  newer_cursor?: string;
  has_more_newer?: boolean;
  total?: number;
  activity_count?: number;
};

function idNum(id: string): number {
  const m = id.match(/(\d+)$/);
  return m ? Number(m[1]) : 0;
}

export function sortComments(items: Comment[]): Comment[] {
  return [...items].sort((a, b) => {
    const byTime = String(a.created_at || '').localeCompare(String(b.created_at || ''));
    if (byTime !== 0) return byTime;
    const byId = idNum(a.id) - idNum(b.id);
    if (byId !== 0) return byId;
    return String(a.id).localeCompare(String(b.id));
  });
}

export function mergeComments(prev: Comment[], incoming: Comment[]): Comment[] {
  const map = new Map<string, Comment>();
  for (const c of prev) map.set(c.id, c);
  for (const c of incoming) map.set(c.id, c);
  return sortComments([...map.values()]);
}

export function useCommentTimeline(
  queryKey: readonly unknown[],
  scopeParams: string,
  scopeKey: string,
) {
  const { data } = useQuery({
    queryKey,
    queryFn: () => api<CommentPageResponse>(`/api/comments?${scopeParams}&limit=200`),
    enabled: !!scopeParams,
  });
  const [comments, setComments] = useState<Comment[]>([]);
  const [total, setTotal] = useState(0);
  const [activityCount, setActivityCount] = useState(0);
  const [hasMore, setHasMore] = useState(false);
  const [loadingOlder, setLoadingOlder] = useState(false);
  const scopeRef = useRef('');
  const newestRef = useRef('');
  const fillingRef = useRef(false);

  const mergeInto = useCallback((items: Comment[]) => {
    if (!items.length) return;
    setComments((prev) => mergeComments(prev, items));
  }, []);

  const fillGap = useCallback(async (cursor: string, activeScope: string) => {
    if (!cursor || fillingRef.current) return;
    fillingRef.current = true;
    try {
      let after = cursor;
      for (let i = 0; i < 10; i++) {
        const res = await api<CommentPageResponse>(
          `/api/comments?${scopeParams}&after=${encodeURIComponent(after)}&limit=500`,
        );
        if (scopeRef.current !== activeScope) return;
        const items = res.items || [];
        if (items.length) {
          mergeInto(items);
          after = items[items.length - 1].id;
        }
        if (!res.has_more_newer || !items.length) break;
      }
    } catch {
      // Next query refresh/SSE will retry the gap; do not disturb the page.
    } finally {
      fillingRef.current = false;
    }
  }, [mergeInto, scopeParams]);

  useEffect(() => {
    if (!data) return;
    const incoming = data.items || [];
    if (scopeRef.current !== scopeKey) {
      scopeRef.current = scopeKey;
      newestRef.current = incoming.length ? incoming[incoming.length - 1].id : '';
      fillingRef.current = false;
      setComments(sortComments(incoming));
      setHasMore(!!data.has_more);
      setTotal(data.total ?? incoming.length);
      setActivityCount(data.activity_count ?? 0);
      return;
    }
    setTotal((prev) => data.total ?? prev);
    setActivityCount((prev) => data.activity_count ?? prev);
    if (!incoming.length) return;
    const prevNewest = newestRef.current;
    mergeInto(incoming);
    const incomingNewest = incoming[incoming.length - 1].id;
    if (prevNewest && !incoming.some((c) => c.id === prevNewest)) {
      void fillGap(prevNewest, scopeKey);
    }
    newestRef.current = incomingNewest;
  }, [data, scopeKey, mergeInto, fillGap]);

  const loadOlder = useCallback(async () => {
    if (loadingOlder || !comments.length || !hasMore) return;
    setLoadingOlder(true);
    try {
      const before = comments[0].id;
      const res = await api<CommentPageResponse>(
        `/api/comments?${scopeParams}&before=${encodeURIComponent(before)}&limit=200`,
      );
      if (scopeRef.current !== scopeKey) return;
      mergeInto(res.items || []);
      setHasMore(!!res.has_more);
      if (res.total !== undefined) setTotal(res.total);
      if (res.activity_count !== undefined) setActivityCount(res.activity_count);
    } catch (err) {
      toast.error(errorText(err));
    } finally {
      setLoadingOlder(false);
    }
  }, [comments, hasMore, loadingOlder, mergeInto, scopeKey, scopeParams]);

  const hasActiveStream = useMemo(
    () => comments.some((c) => {
      const p = c.payload || {};
      const st = c.state || p.state || '';
      return p.type === 'stream' && (st === 'queued' || st === 'running');
    }),
    [comments],
  );

  return { comments, total, activityCount, hasMore, loadingOlder, loadOlder, hasActiveStream };
}
