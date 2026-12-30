import { TailShareClient, type Open } from "./client.ts";

// Trusted desktop process only. The native host provisions one identity,
// opens its authenticated C session and owns the handle until close.
export async function showQueue(open: Open, renderCount: (count: number) => void, signal: AbortSignal) {
  const client = new TailShareClient(open);
  const stop = () => {
    void client.close();
  };
  signal.addEventListener("abort", stop, { once: true });
  try {
    while (!signal.aborted) {
      const current = await client.next();
      if (!signal.aborted) renderCount(current.jobs.length);
    }
  } catch (error) {
    if (!signal.aborted) throw error;
  } finally {
    signal.removeEventListener("abort", stop);
    await client.close();
  }
}
