import { expect, mock, spyOn, test } from 'bun:test';
import { api } from '../../../lib/api';
import { getApiBasePath, setApiBasePath } from '../../../lib/remoteTarget';
import { watchRoomTransferImage } from './RoomTransferImagePreview';

test('image previews fetch only in view and discard stale responses and URLs', async () => {
  const original = globalThis.IntersectionObserver;
  const scope = getApiBasePath();
  const observe = mock(() => {});
  const unobserve = mock(() => {});
  let change!: (entries: Partial<IntersectionObserverEntry>[]) => void;
  Object.assign(globalThis, {
    IntersectionObserver: class {
      observe = observe;
      unobserve = unobserve;
      constructor(callback: typeof change) {
        change = callback;
      }
    },
  });
  const target = {} as Element;
  const visible = (isIntersecting: boolean) => change([{ target, isIntersecting }]);
  const image = new Blob(['image']);
  let resolve!: (blob: Blob) => void;
  const first = new Promise<Blob>((done) => {
    resolve = done;
  });
  const fetch = spyOn(api, 'fetchRoomTransferBlob')
    .mockResolvedValue(image)
    .mockReturnValueOnce(first);
  const create = spyOn(URL, 'createObjectURL')
    .mockReturnValueOnce('blob:1')
    .mockReturnValueOnce('blob:2');
  const revoke = spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});
  const show = mock((_url: string | null) => {});
  try {
    const stop = watchRoomTransferImage(
      target,
      { roomId: 'room', transferId: 'tr', token: 'token', participantId: 'viewer' },
      show,
    );
    expect(observe).toHaveBeenCalledWith(target);
    visible(false);
    expect(fetch).not.toHaveBeenCalled();
    visible(true);
    visible(true);
    expect(fetch).toHaveBeenCalledTimes(1);
    visible(false);
    expect(fetch.mock.calls[0][4]?.aborted).toBe(true);
    visible(true);
    resolve(image);
    await first;
    expect(create).toHaveBeenCalledTimes(1);
    expect(show).toHaveBeenLastCalledWith('blob:1');
    visible(false);
    expect(revoke).toHaveBeenCalledWith('blob:1');
    expect(show).toHaveBeenLastCalledWith(null);
    setApiBasePath('/api/remote/https/other');
    visible(true);
    expect(fetch).toHaveBeenCalledTimes(2);
    setApiBasePath(scope);
    visible(true);
    await Promise.resolve();
    expect(show).toHaveBeenLastCalledWith('blob:2');
    stop();
    visible(true);
    expect(unobserve).toHaveBeenCalledWith(target);
    expect(fetch).toHaveBeenCalledTimes(3);
    expect(revoke).toHaveBeenCalledWith('blob:2');
  } finally {
    setApiBasePath(scope);
    Object.assign(globalThis, { IntersectionObserver: original });
    mock.restore();
  }
});
