export interface Packet {
  id: string;
  weight: number;
}

export class Router {
  private readonly scale: number;

  constructor(scale: number) {
    this.scale = scale;
  }

  public score(packet: Packet): number {
    if (packet.weight <= 0) {
      return 0;
    }
    return normalize(packet.weight * this.scale);
  }
}

export function normalize(value: number): number {
  return value > 100 ? 100 : value;
}
