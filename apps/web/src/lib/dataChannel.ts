const dataChannelTextDecoder = new TextDecoder();

export function decodeDataChannelText(data: unknown): string | null {
  if (typeof data === 'string') return data;
  if (data instanceof ArrayBuffer) {
    return dataChannelTextDecoder.decode(new Uint8Array(data));
  }
  if (ArrayBuffer.isView(data)) {
    return dataChannelTextDecoder.decode(
      new Uint8Array(data.buffer, data.byteOffset, data.byteLength),
    );
  }
  return null;
}
