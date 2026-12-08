import { Router, Packet } from './router';

export function dispatchAll(packets: Packet[]): number {
  const router = new Router(4);
  let total = 0;
  for (const pkt of packets) {
    total += router.score(pkt);
  }
  return total;
}

export function bootstrap(): number {
  return dispatchAll([
    { id: 'a', weight: 5 },
    { id: 'b', weight: 12 },
  ]);
}
