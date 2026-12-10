import { describe, expect, it } from 'bun:test';
import worker, {
  type B2BSignalMsg,
  type DurableObjectNamespaceLike,
  type RoomSocket,
  SignalRoom,
} from './index';

class MockSocket implements RoomSocket {
  sent: B2BSignalMsg[] = [];
  closed = false;
  private listeners = new Map<string, Array<(ev: { data?: unknown }) => void>>();

  accept() {}
  send(data: string) {
    this.sent.push(JSON.parse(data) as B2BSignalMsg);
  }
  close() {
    this.closed = true;
    this.emit('close', {});
  }
  addEventListener(event: string, listener: (ev: { data?: unknown }) => void) {
    const arr = this.listeners.get(event) ?? [];
    arr.push(listener);
    this.listeners.set(event, arr);
  }
  emit(event: string, ev: { data?: unknown }) {
    for (const fn of this.listeners.get(event) ?? []) fn(ev);
  }
  sendFromClient(msg: B2BSignalMsg) {
    this.emit('message', { data: JSON.stringify(msg) });
  }
}

function makeTestNamespace() {
  const rooms = new Map<string, SignalRoom>();
  const ns: DurableObjectNamespaceLike = {
    idFromName: (name) => ({ toString: () => name }),
    get: (id) => {
      const key = id.toString();
      let room = rooms.get(key);
      if (!room) {
        room = new SignalRoom(undefined, undefined, () => [new MockSocket(), new MockSocket()]);
        rooms.set(key, room);
      }
      return { fetch: (req) => room.fetch(req) };
    },
  };
  return { ns, rooms };
}

describe('signal-worker Browser-to-Browser signaling relay', () => {
  it('creates rooms, validates 6-digit PIN + token, and relays host/guest SDP & ICE', async () => {
    const { ns, rooms } = makeTestNamespace();

    // 1. Create room
    const createRes = await worker.fetch(
      new Request('https://signal.tailassist.dev/api/b2b/rooms', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ host_name: 'MacBook Safari', title: 'Browser P2P Demo' }),
      }),
      { SIGNAL_ROOMS: ns },
    );
    expect(createRes.status).toBe(201);
    const created = (await createRes.json()) as {
      room_id: string;
      host_token: string;
      guest_token: string;
      pin: string;
    };
    expect(created.room_id.startsWith('b2b_')).toBe(true);
    expect(created.pin).toMatch(/^\d{6}$/);

    // 2. Attach host mock socket
    const roomObj = rooms.get(created.room_id);
    expect(roomObj).toBeDefined();
    if (!roomObj) return;
    const hostSock = new MockSocket();
    roomObj.attachSocket(hostSock, 'b2b_host', true);

    // 3. Reject wrong PIN
    const badJoin = await worker.fetch(
      new Request(`https://signal.tailassist.dev/api/b2b/rooms/${created.room_id}/join`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          token: created.guest_token,
          pin: created.pin === '000000' ? '111111' : '000000',
          display_name: 'Intruder',
        }),
      }),
      { SIGNAL_ROOMS: ns },
    );
    expect(badJoin.status).toBe(403);

    // 4. Join with valid token + PIN -> host receives b2b_knock
    const okJoin = await worker.fetch(
      new Request(`https://signal.tailassist.dev/api/b2b/rooms/${created.room_id}/join`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          token: created.guest_token,
          pin: created.pin,
          display_name: 'Linux Chrome',
        }),
      }),
      { SIGNAL_ROOMS: ns },
    );
    expect(okJoin.status).toBe(200);
    const joined = (await okJoin.json()) as { peer_id: string };
    expect(hostSock.sent.some((m) => m.type === 'b2b_knock' && m.from === joined.peer_id)).toBe(
      true,
    );

    // 5. Attach guest socket, confirm unapproved guest cannot send SDP offer
    const guestSock = new MockSocket();
    roomObj.attachSocket(guestSock, joined.peer_id, false);
    const hostBefore = hostSock.sent.length;
    guestSock.sendFromClient({ type: 'b2b_sdp_offer', payload: { sdp: 'blocked' } });
    expect(hostSock.sent.length).toBe(hostBefore);

    // 6. Host approves guest -> guest receives b2b_approved -> SDP offer & answer relay cleanly
    hostSock.sendFromClient({ type: 'b2b_approved', to: joined.peer_id });
    expect(guestSock.sent.some((m) => m.type === 'b2b_approved')).toBe(true);

    guestSock.sendFromClient({ type: 'b2b_sdp_offer', payload: { sdp: 'v=0-p2p-offer' } });
    expect(
      hostSock.sent.some(
        (m) =>
          m.type === 'b2b_sdp_offer' && (m.payload as { sdp?: string })?.sdp === 'v=0-p2p-offer',
      ),
    ).toBe(true);

    hostSock.sendFromClient({
      type: 'b2b_sdp_answer',
      to: joined.peer_id,
      payload: { sdp: 'v=0-p2p-answer' },
    });
    expect(
      guestSock.sent.some(
        (m) =>
          m.type === 'b2b_sdp_answer' && (m.payload as { sdp?: string })?.sdp === 'v=0-p2p-answer',
      ),
    ).toBe(true);
  });
});
