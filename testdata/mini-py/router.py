from typing import Protocol


class Scorer(Protocol):
    def score(self, weight: int) -> int:
        ...


class Router(Scorer):
    def __init__(self, scale: int) -> None:
        self.scale = scale

    @staticmethod
    def clamp_scale(scale: int) -> int:
        return scale if scale > 0 else 1

    def score(self, weight: int) -> int:
        if weight <= 0:
            return 0
        elif weight > 50 and self.scale > 1:
            return normalize(weight * self.clamp_scale(self.scale))
        return normalize(weight * self.scale)


def normalize(value: int) -> int:
    return 100 if value > 100 else value
