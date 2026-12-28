// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.UI.Xaml.Input;
using Microsoft.UI.Xaml.Media;
using Windows.Foundation;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>
/// Where one is, part by part. A part leads there, the arrow behind it opens the folders in it, and
/// a click beside them turns all of it into a field to type in.
/// </summary>
internal sealed partial class AddressBar : Grid
{
    private readonly Crumbs parts = new();
    private readonly TextBox box = new() { Visibility = Visibility.Collapsed, FontSize = 12, MinHeight = 0, Height = 30, Padding = new Thickness(9, 6, 9, 3), IsSpellCheckEnabled = false, BorderThickness = default };
    private readonly Border ground = new() { CornerRadius = new CornerRadius(4), BorderThickness = new Thickness(1), Style = Paint.Style("AddressBox") };
    private string path = "";
    private List<(string Name, string Path)> all = [];

    public AddressBar()
    {
        Height = 32;
        AutomationProperties.SetName(box, "Address");
        ground.Child = new Grid { Children = { parts, box } };
        Children.Add(ground);
        ground.PointerPressed += (_, args) => { if (args.GetCurrentPoint(this).Properties.IsLeftButtonPressed && ReferenceEquals(args.OriginalSource, parts) || ReferenceEquals(args.OriginalSource, ground)) { Edit(); args.Handled = true; } };
        box.LostFocus += (_, _) => Close();
        box.KeyDown += (_, args) =>
        {
            if (args.Key == VirtualKey.Escape) { Close(); Left?.Invoke(); }
            else if (args.Key == VirtualKey.Enter) { var typed = box.Text; Close(); Typed?.Invoke(typed); Left?.Invoke(); }
            else return;
            args.Handled = true;
        };
    }

    /// <summary>One of its parts was chosen.</summary>
    public event Action<string>? Went;
    /// <summary>Something was typed as a place.</summary>
    public event Action<string>? Typed;
    /// <summary>One is done with typing, so the keys belong to the files again.</summary>
    public event Action? Left;
    /// <summary>The folders in a folder; null when they cannot be read.</summary>
    public Func<string, Task<IReadOnlyList<(string Name, string Path, ImageSource? Icon)>?>>? Inside { get; set; }

    public void Show(string place, ImageSource? icon, string top, IReadOnlyList<(string Name, string Path)> folders, string now)
    {
        path = now;
        all = [(place, top), .. folders];
        parts.Children.Clear();
        // What does not fit is in the menu at the beginning.
        var rest = Arrow("\uE712", "Folders that have no room here");
        rest.Click += (_, _) => Offer(rest, [.. all.Take(parts.First).Reverse().Select(f => (f.Name, f.Path, (ImageSource?)null))]);
        parts.Children.Add(rest);
        foreach (var (at, (name, target)) in all.Index())
        {
            var words = new TextBlock { Text = name, FontSize = 12 };
            var button = new Button { Style = Paint.Style("FileButton"), Height = 26, MinWidth = 0, Padding = new Thickness(6, 0, 6, 1), Content = at == 0 && icon is not null ? new StackPanel { Orientation = Orientation.Horizontal, Spacing = 7, Children = { new Image { Source = icon, Width = 16, Height = 16 }, words } } : words };
            AutomationProperties.SetName(button, name);
            button.Click += (_, _) => Went?.Invoke(target);
            parts.Children.Add(button);
            var arrow = Arrow("\uE76C", $"Folders in {name}");
            arrow.Click += async (_, _) => Offer(arrow, Inside is { } inside ? await inside(target) : null);
            parts.Children.Add(arrow);
        }
        Close();
    }

    private static Button Arrow(string glyph, string name)
    {
        var button = new Button { Style = Paint.Style("FileButton"), Height = 26, MinWidth = 0, Width = 20, Padding = default, Content = new FontIcon { Glyph = glyph, FontSize = glyph == "\uE712" ? 12 : 8 } };
        AutomationProperties.SetName(button, name);
        ToolTipService.SetToolTip(button, name);
        return button;
    }

    private void Offer(Button from, IReadOnlyList<(string Name, string Path, ImageSource? Icon)>? folders)
    {
        if (!from.IsLoaded) return;
        // A new one each time, see Bars.Opens.
        var menu = new MenuFlyout { Placement = Microsoft.UI.Xaml.Controls.Primitives.FlyoutPlacementMode.BottomEdgeAlignedLeft };
        foreach (var (name, target, icon) in (folders ?? []).Take(200))
        {
            var item = new MenuFlyoutItem { Text = name, FontSize = 12 };
            if (icon is not null) item.Icon = new ImageIcon { Source = icon };
            item.Click += (_, _) => Went?.Invoke(target);
            menu.Items.Add(item);
        }
        if (menu.Items.Count == 0) menu.Items.Add(new MenuFlyoutItem { Text = folders is null ? "This folder can’t be read" : "No folders", IsEnabled = false, FontSize = 12 });
        menu.ShowAt(from);
    }

    public bool IsEditing => box.Visibility == Visibility.Visible;

    public void Edit()
    {
        (box.Text, box.Visibility, parts.Visibility) = (path, Visibility.Visible, Visibility.Collapsed);
        box.UpdateLayout();
        box.Focus(FocusState.Programmatic);
        box.SelectAll();
    }

    private void Close() => (box.Visibility, parts.Visibility) = (Visibility.Collapsed, Visibility.Visible);

    /// <summary>The parts beside each other. When there is too little room the first ones make way.</summary>
    private sealed partial class Crumbs : Panel
    {
        /// <summary>How many of the parts are not shown.</summary>
        public int First { get; private set; }

        public Crumbs() => Background = Paint.Solid(Microsoft.UI.Colors.Transparent);

        protected override Size MeasureOverride(Size available)
        {
            foreach (var child in Children) child.Measure(new(double.PositiveInfinity, available.Height));
            if (Children.Count == 0) return default;
            // The last arrow keeps its room, and a little is left to click beside.
            var room = available.Width - 28;
            var parts = (Children.Count - 1) / 2;
            double Wide(int at) => Children[1 + 2 * at].DesiredSize.Width + Children[2 + 2 * at].DesiredSize.Width;
            var used = Enumerable.Range(0, parts).Sum(Wide);
            var first = 0;
            if (used > room) for (used += Children[0].DesiredSize.Width; used > room && first < parts - 1; first++) used -= Wide(first);
            First = first;
            return new(double.IsInfinity(available.Width) ? used : available.Width, 26);
        }

        protected override Size ArrangeOverride(Size size)
        {
            var x = 3.0;
            for (var i = 0; i < Children.Count; i++)
            {
                var isSeen = i == 0 ? First > 0 : (i - 1) / 2 >= First;
                var width = isSeen ? Math.Min(Children[i].DesiredSize.Width, Math.Max(0, size.Width - x)) : 0;
                Children[i].Arrange(new(isSeen ? x : -3000, (size.Height - 26) / 2, width, 26));
                x += width;
            }
            return size;
        }
    }
}
