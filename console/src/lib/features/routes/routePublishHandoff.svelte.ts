export type PublishedRouteHandoff = { readonly slug: string; readonly revision: number };

class RoutePublishHandoffStore {
  current = $state<PublishedRouteHandoff | null>(null);

  set(handoff: PublishedRouteHandoff) {
    this.current = handoff;
  }

  clear() {
    this.current = null;
  }
}

export const routePublishHandoff = new RoutePublishHandoffStore();
