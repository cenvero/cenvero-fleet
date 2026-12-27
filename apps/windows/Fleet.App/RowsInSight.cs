// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.UI.Xaml.Media;
using Windows.Foundation;

namespace Fleet.App;

/// <summary>For the tests: whether the lines of the lists that are shown say something that can be seen.</summary>
internal static class RowsInSight
{
    /// <summary>A line with its first words and where they are in the window; without words it says nothing.</summary>
    internal sealed record Row(string List, FrameworkElement Item, string Words, Rect Place);

    /// <summary>How many lines were looked at in pictures.</summary>
    public static int Seen { get; private set; }

    public static int Filled(MainWindow window) => Of(window).Count(r => r.Words.Length > 0);

    /// <summary>The lines that are wholly in sight.</summary>
    public static List<Row> Of(MainWindow window)
    {
        List<Row> all = [];
        Rect Place(FrameworkElement item) => item.TransformToVisual(window.Content).TransformBounds(new(0, 0, item.ActualWidth, item.ActualHeight));
        void Walk(DependencyObject item)
        {
            if (item is UIElement { Visibility: Visibility.Collapsed }) return;
            if (item is ListViewBase { ActualHeight: > 0 } list) { Add(list); return; }
            for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++) Walk(VisualTreeHelper.GetChild(item, i));
        }
        void Add(ListViewBase list)
        {
            var frame = Place(list);
            frame.Intersect(new(0, 0, window.Content.ActualSize.X, window.Content.ActualSize.Y));
            if (frame.IsEmpty) return;
            for (var i = 0; i < list.Items.Count; i++)
            {
                if (list.ContainerFromIndex(i) is not FrameworkElement { ActualHeight: > 0 } row) continue;
                var at = Place(row);
                if (at.Top < frame.Top - 1 || at.Bottom > frame.Bottom + 1) continue;
                var words = First(row);
                // A log can have empty lines.
                if (words is null && list.Name == "Lines") continue;
                all.Add(new(AutomationProperties.GetName(list) is { Length: > 0 } name ? name : list.Name, row, words is null ? "" : Text(words), words is null ? at : Place(words)));
            }
        }
        Walk(window.Content);
        return all;
    }

    private static string Text(TextBlock item) => item.Text.Trim().Length > 0 ? item.Text.Trim() : string.Concat(item.Inlines.OfType<Microsoft.UI.Xaml.Documents.Run>().Select(r => r.Text)).Trim();

    /// <summary>The first words below an element that have a size and are not transparent. A sign is not one.</summary>
    private static TextBlock? First(DependencyObject item)
    {
        if (item is UIElement { Visibility: Visibility.Collapsed } or UIElement { Opacity: < 0.1 } or IconElement) return null;
        if (item is TextBlock { ActualWidth: > 1, ActualHeight: > 1 } words && Text(words).Length > 0) return words;
        for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++) if (First(VisualTreeHelper.GetChild(item, i)) is { } below) return below;
        return null;
    }

    /// <summary>Nothing else of the window lies over the middle of an element.</summary>
    public static bool IsFree(MainWindow window, FrameworkElement item, Rect place)
    {
        DependencyObject? top = VisualTreeHelper.FindElementsInHostCoordinates(new Point(place.X + place.Width / 2, place.Y + place.Height / 2), window.Content).FirstOrDefault();
        for (; top is not null; top = VisualTreeHelper.GetParent(top)) if (ReferenceEquals(top, item)) return true;
        return false;
    }

    /// <summary>Looks at the picture itself: where the first words of a line are, something stands out from the ground.</summary>
    public static void Judge(MainWindow window, byte[] picture, Native.Rect frame, string scene, SortedSet<string> wrong)
    {
        var rows = Of(window);
        foreach (var empty in rows.Where(r => r.Words.Length == 0).GroupBy(r => r.List)) wrong.Add($"{scene}: {empty.Count()} of {rows.Count} lines in “{empty.Key}” say nothing");
        // What is open lies over the lines.
        if (window.open is not null || VisualTreeHelper.GetOpenPopupsForXamlRoot(window.Content.XamlRoot).Any(p => p.Child is not null and not ToolTip)) return;
        var corner = default(Native.Point);
        Native.ClientToScreen(window.Handle, ref corner);
        var (scale, width, height) = (window.Content.XamlRoot.RasterizationScale, frame.Right - frame.Left, frame.Bottom - frame.Top);
        foreach (var row in rows.Where(r => r.Words.Length > 0 && IsFree(window, r.Item, r.Place)))
        {
            int X(double x) => Math.Clamp((int)(x * scale) + corner.X - frame.Left, 0, width - 1);
            int Y(double y) => Math.Clamp((int)(y * scale) + corner.Y - frame.Top, 0, height - 1);
            var (least, most) = (255, 0);
            for (var y = Y(row.Place.Top); y <= Y(row.Place.Bottom); y++)
                for (var x = X(row.Place.Left); x <= X(row.Place.Right); x++)
                {
                    var at = 4 * (y * width + x);
                    var light = (picture[at] + 6 * picture[at + 1] + 3 * picture[at + 2]) / 10;
                    (least, most) = (Math.Min(least, light), Math.Max(most, light));
                }
            Seen++;
            if (most - least < 30) wrong.Add($"{scene}: “{row.Words[..Math.Min(24, row.Words.Length)]}” in “{row.List}” cannot be seen in the picture");
        }
    }
}
