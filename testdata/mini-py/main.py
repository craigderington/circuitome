from router import Router, normalize


def dispatch_all(weights: list[int]) -> int:
    router = Router(4)
    total = 0
    for weight in weights:
        if weight > 0:
            total += router.score(weight)
    return normalize(total)


def bootstrap() -> int:
    return dispatch_all([5, 12, -1])
