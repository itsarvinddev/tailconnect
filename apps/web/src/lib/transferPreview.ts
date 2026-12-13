const MAX_PREVIEW_BYTES = 8 * 1024 * 1024;

export function isPreviewImage(type: string, size?: number): boolean {
  return (
    (size === undefined ||
      (Number.isSafeInteger(size) && size >= 0 && size <= MAX_PREVIEW_BYTES)) &&
    /^image\/(png|jpe?g|gif|webp|avif)$/i.test(type)
  );
}

// The feed opens these URLs in a new tab. Recheck the actual response type
// and count decoded bytes even if a proxy omits or changes Content-Length.
export async function readTransferPreview(response: Response): Promise<Blob> {
  const type = response.headers.get('Content-Type')?.split(';', 1)[0].trim() ?? '';
  const length = response.headers.get('Content-Length');
  if (
    response.status !== 200 ||
    !response.body ||
    !isPreviewImage(type, length === null ? undefined : Number(length))
  ) {
    await response.body?.cancel().catch(() => {});
    throw new Error('Invalid image preview response');
  }
  let remaining = MAX_PREVIEW_BYTES;
  const limited = response.body.pipeThrough(
    new TransformStream<Uint8Array, Uint8Array>({
      transform(chunk, controller) {
        remaining -= chunk.byteLength;
        if (remaining < 0) throw new Error('Image preview exceeds 8 MiB');
        controller.enqueue(chunk);
      },
    }),
  );
  return new Response(limited, { headers: { 'Content-Type': type } }).blob();
}
