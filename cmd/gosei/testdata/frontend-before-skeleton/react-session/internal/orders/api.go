package orders

// This file is the contract of the orders module: what other modules may
// use. It is empty because no module depends on orders yet. Everything in
// internal/core — the service, the domain model, the API types — stays
// closed to other modules; the Go compiler refuses their imports of it.
//
// When another module needs something from orders, declare it here: the
// types it sees and methods of Module that return them, mapping from the
// service so that only what is declared here is exposed. For instance:
//
//	// Order is a order as other modules see it.
//	type Order struct {
//		ID   uuid.UUID
//		Name string
//	}
//
//	// ErrNotFound is returned when there is no order with the ID.
//	var ErrNotFound = core.ErrNotFound
//
//	// Order returns the order with the ID, or ErrNotFound.
//	func (m *Module) Order(ctx context.Context, id uuid.UUID) (Order, error) {
//		item, err := m.service.Get(ctx, id)
//		if err != nil {
//			return Order{}, err
//		}
//		return Order{ID: item.ID, Name: item.Name}, nil
//	}
//
// (Module then keeps the service: add a service field and set it in New.)
// The other module takes the contract in its constructor, through an
// interface of its own with only what it uses, asserts in its module.go
// that this module satisfies that interface, X —
// var _ core.X = (*orders.Module)(nil), which also declares the
// dependency — and main.go passes this module to it:
//
//	orderModule := orders.New(…)
//	app.Use(orderModule, other.New(…, orderModule))
//
// See "Modules and their boundaries" in the guide (docs/modules.md).
