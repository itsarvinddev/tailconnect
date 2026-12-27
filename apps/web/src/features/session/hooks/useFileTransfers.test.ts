import { afterEach, describe, expect, spyOn, test } from 'bun:test';
import type { TransferRecord } from '@tailconnect/protocol';
import { ApiError, api } from '../../../lib/api';
import { uploadRoomFileChunks } from './useFileTransfers';

const file = new File(['data'], 'data.txt');
const offer: TransferRecord = {
  id: 'file',
  status: 'approved',
  bytes_transferred: 0,
  size_bytes: file.size,
  sender_peer_id: 'peer',
  safe_file_name: file.name,
  mime_type: 'text/plain',
  created_at: '',
  updated_at: '',
};
const completed: TransferRecord = { ...offer, status: 'completed', bytes_transferred: file.size };
const partial: TransferRecord = { ...offer, status: 'in_progress', bytes_transferred: 2 };

function resume(checkOffset = true) {
  return uploadRoomFileChunks(offer, file, 'room', 'peer', 'token', checkOffset, () => {});
}

describe('HTTP upload after WebRTC interruption', () => {
  const list = api.listRoomTransfers;
  const upload = api.uploadRoomTransferChunk;
  afterEach(() => {
    api.listRoomTransfers = list;
    api.uploadRoomTransferChunk = upload;
  });

  test('a lost first ack resumes at the committed offset', async () => {
    spyOn(api, 'listRoomTransfers').mockResolvedValue({ transfers: [partial] });
    const post = spyOn(api, 'uploadRoomTransferChunk').mockResolvedValue(completed);
    expect(await resume()).toEqual(completed);
    expect(post).toHaveBeenCalledTimes(1);
    const [, , , , offset, body] = post.mock.calls[0];
    expect(offset).toBe(2);
    expect(await (body as Blob).text()).toBe('ta');
  });

  test('a lost completion ack never uploads a duplicate chunk', async () => {
    spyOn(api, 'listRoomTransfers').mockResolvedValue({ transfers: [completed] });
    const post = spyOn(api, 'uploadRoomTransferChunk').mockResolvedValue(completed);
    expect(await resume()).toEqual(completed);
    expect(post).not.toHaveBeenCalled();
  });

  test('a late SCTP commit triggers a bounded progress refresh', async () => {
    const get = spyOn(api, 'listRoomTransfers')
      .mockResolvedValueOnce({ transfers: [offer] })
      .mockResolvedValueOnce({ transfers: [completed] });
    const post = spyOn(api, 'uploadRoomTransferChunk').mockRejectedValueOnce(
      new ApiError('Offset changed', 409, 'offset_mismatch'),
    );
    expect(await resume()).toEqual(completed);
    expect(get).toHaveBeenCalledTimes(2);
    expect(post).toHaveBeenCalledTimes(1);
  });

  test('a persistent conflict gives up after two retries', async () => {
    spyOn(api, 'listRoomTransfers').mockResolvedValue({ transfers: [partial] });
    const post = spyOn(api, 'uploadRoomTransferChunk').mockRejectedValue(
      new ApiError('Offset changed', 409, 'offset_mismatch'),
    );
    await expect(resume()).rejects.toThrow('Offset changed');
    expect(post).toHaveBeenCalledTimes(3);
  });

  test('invalid completion metadata cannot skip upload verification', async () => {
    spyOn(api, 'listRoomTransfers').mockResolvedValue({
      transfers: [{ ...completed, bytes_transferred: file.size - 1 }],
    });
    const post = spyOn(api, 'uploadRoomTransferChunk').mockResolvedValue(completed);
    await expect(resume()).rejects.toThrow('could not be confirmed');
    expect(post).not.toHaveBeenCalled();
  });

  test('no extra status poll for plain HTTP and no loop on an unchanged offset', async () => {
    const get = spyOn(api, 'listRoomTransfers').mockResolvedValue({ transfers: [offer] });
    const post = spyOn(api, 'uploadRoomTransferChunk').mockResolvedValue(offer);
    await expect(resume(false)).rejects.toThrow('Unexpected file upload acknowledgment');
    expect(post).toHaveBeenCalledTimes(1);
    expect(get).not.toHaveBeenCalled();
  });
});
