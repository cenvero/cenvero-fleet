// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.UI.Input;
using Microsoft.UI.Xaml.Input;
using Microsoft.UI.Xaml.Media;
using Windows.Foundation;

namespace Fleet.App.Views;

/// <summary>A place of this PC with a name and an icon of its own: a drive, or a folder such as Downloads.</summary>
public sealed record FileSpot(string Title, string Path, string Type, Func<double, double, ImageSource?> Icon)
{
    public static List<FileSpot> All(AppModel model)
    {
        FileSpot Known(Guid folder, string title, string path) => new(Controls.ShellIcons.Place(folder, 16, 1).Name is { Length: > 0 } name ? name : title, path, "File folder", (size, scale) => Controls.ShellIcons.Place(folder, size, scale).Icon);
        FileSpot Disk(string title, string root) => new(title, root, "Local Disk", (size, scale) => Controls.ShellIcons.Stock(Controls.ShellIcons.Drive, size, scale));
        if (model.IsDemo) return [Known(Controls.ShellIcons.Desktop, "Desktop", DemoFiles.Home + @"\Desktop"), Known(Controls.ShellIcons.Documents, "Documents", DemoFiles.Home + @"\Documents"), Known(Controls.ShellIcons.Downloads, "Downloads", DemoFiles.Home + @"\Downloads"), Disk("Local Disk (C:)", @"C:\")];
        List<FileSpot> all =
        [
            Known(Controls.ShellIcons.Desktop, "Desktop", Environment.GetFolderPath(Environment.SpecialFolder.DesktopDirectory)), Known(Controls.ShellIcons.Documents, "Documents", Environment.GetFolderPath(Environment.SpecialFolder.MyDocuments)),
            Known(Controls.ShellIcons.Downloads, "Downloads", global::Windows.Storage.UserDataPaths.GetDefault().Downloads),
        ];
        foreach (var drive in DriveInfo.GetDrives())
        {
            // A drive that is far away or empty is not waited for.
            if (drive.DriveType != DriveType.Fixed) { all.Add(Disk($"{(drive.DriveType == DriveType.Network ? "Network Drive" : drive.DriveType == DriveType.CDRom ? "Disc Drive" : "Drive")} ({drive.Name.TrimEnd('\\')})", drive.Name)); continue; }
            all.Add(new(Controls.ShellIcons.Disk(drive.Name, 16, 1).Name, drive.Name, "Local Disk", (size, scale) => Controls.ShellIcons.Disk(drive.Name, size, scale).Icon));
        }
        return [.. all.Where(s => s.Path.Length > 0)];
    }
}

/// <summary>One file or folder of a list, or a place of this PC.</summary>
public sealed partial class FileRow(FileEntry entry, FileColumns columns, double scale, FileSpot? spot = null) : Observable
{
    private double scale = scale;
    /// <summary>Not public: the markup would want to write to it.</summary>
    internal FileEntry Entry { get; private set; } = entry;
    public FileColumns Columns { get; } = columns;
    public string Name => Entry.Name;
    /// <summary>The name as it is shown.</summary>
    public string Shown => Entry.Shown;
    public string Type => spot?.Type ?? Controls.ShellIcons.Type(Entry);
    public string Date => Entry.At is { Year: > 1601 } at ? at.ToLocalTime().ToString("g", System.Globalization.CultureInfo.CurrentCulture) : "";
    public string Size => Entry.IsFolder ? "" : Numbers.Kilobytes(Entry.Size);
    public string Spoken => string.Join(", ", new[] { Shown, Type, Date, Size }.Where(t => t.Length > 0));
    public string More => string.Join(Environment.NewLine, new[] { Shown, $"Type: {Type}", Entry.IsFolder ? "" : $"Size: {Numbers.Bytes(Entry.Size)}", Date.Length > 0 ? $"Date modified: {Date}" : "" }.Where(t => t.Length > 0));
    public ImageSource? Small => spot is not null ? spot.Icon(16, scale) : Controls.ShellIcons.For(Entry.Name, Entry.IsFolder, Entry.IsLink, 16, scale);
    public ImageSource? Large => spot is not null ? spot.Icon(72, scale) : Controls.ShellIcons.For(Entry.Name, Entry.IsFolder, Entry.IsLink, 72, scale);
    /// <summary>What is hidden or was cut is only half there.</summary>
    public double Dim => IsCut || Entry.IsHidden ? 0.5 : 1;
    public bool IsCut { get; set { if (field == value) return; field = value; Tell(nameof(Dim)); } }

    public void Take(FileEntry now) { if (now == Entry) return; Entry = now; Tell(""); }
    public void Scale(double now) { if (now == scale) return; scale = now; Tell(""); }
}

/// <summary>How wide the columns are. The name takes what is left, unless somebody has set it.</summary>
public sealed class FileColumns
{
    public static readonly (FileColumn Column, string Title)[] All = [(FileColumn.Name, "Name"), (FileColumn.Date, "Date modified"), (FileColumn.Type, "Type"), (FileColumn.Size, "Size")];
    private readonly double[] wide = [0, 150, 150, 92];

    public event Action? Changed;

    public FileColumns(double[]? kept)
    {
        if (kept is { Length: 4 }) for (var i = 0; i < 4; i++) wide[i] = Math.Clamp(kept[i], i == 0 ? 0 : 50, 1200);
    }

    public double[] Kept => [.. wide];

    public void Set(int column, double width)
    {
        wide[column] = Math.Clamp(width, 50, 1200);
        Changed?.Invoke();
    }

    /// <summary>Where each of them begins and how wide it is. In little room the name comes first, then the date.</summary>
    public (double X, double Width)[] Place(double room)
    {
        const double least = 130, edge = 8;
        var now = (double[])wide.Clone();
        room -= 2 * edge;
        foreach (var column in new[] { 2, 3, 1 }) if (room - now[1] - now[2] - now[3] < least) now[column] = 0;
        var left = room - now[1] - now[2] - now[3];
        now[0] = wide[0] > 0 ? Math.Min(wide[0], Math.Max(least, left)) : Math.Max(least, Math.Min(left, 620));
        var at = edge;
        return [.. now.Select(width => { var spot = (at, width); at += width; return spot; })];
    }
}

/// <summary>The cells of a line, or the names of the columns: each child in its column.</summary>
public sealed partial class FileCells : Panel
{
    public FileCells()
    {
        Loaded += (_, _) => { if (Columns is { } now) { now.Changed -= InvalidateMeasure; now.Changed += InvalidateMeasure; } };
        Unloaded += (_, _) => { if (Columns is { } now) now.Changed -= InvalidateMeasure; };
    }

    public FileColumns? Columns { get; set { field = value; InvalidateMeasure(); } }

    protected override Size MeasureOverride(Size available)
    {
        var width = double.IsInfinity(available.Width) ? 900 : available.Width;
        double high = 0;
        if (Columns?.Place(width) is not { } spots) return new(width, 0);
        for (var i = 0; i < Children.Count && i < spots.Length; i++) { Children[i].Measure(new(spots[i].Width, available.Height)); high = Math.Max(high, Children[i].DesiredSize.Height); }
        return new(width, high);
    }

    protected override Size ArrangeOverride(Size size)
    {
        if (Columns?.Place(size.Width) is { } spots)
            for (var i = 0; i < Children.Count && i < spots.Length; i++) Children[i].Arrange(spots[i].Width > 0 ? new(spots[i].X, 0, spots[i].Width, size.Height) : new(-2000, 0, 0, 0));
        return size;
    }
}

/// <summary>The line between two columns, which can be moved.</summary>
internal sealed partial class Grip : Grid
{
    private double from, wide;

    /// <summary>What it changes, how wide that is now, and what it says about it.</summary>
    public Grip(Func<double> now, Action<double> set, Action? fit = null, Action? done = null)
    {
        (Width, Background, HorizontalAlignment) = (9, Controls.Paint.Solid(Microsoft.UI.Colors.Transparent), HorizontalAlignment.Right);
        ProtectedCursor = InputSystemCursor.Create(InputSystemCursorShape.SizeWestEast);
        PointerPressed += (_, args) => { (from, wide) = (args.GetCurrentPoint(null).Position.X, now()); CapturePointer(args.Pointer); args.Handled = true; };
        PointerMoved += (_, args) => { if (PointerCaptures?.Count > 0) { set(wide + args.GetCurrentPoint(null).Position.X - from); args.Handled = true; } };
        PointerReleased += (_, args) => { ReleasePointerCapture(args.Pointer); done?.Invoke(); args.Handled = true; };
        if (fit is not null) DoubleTapped += (_, args) => { fit(); done?.Invoke(); args.Handled = true; };
    }
}

/// <summary>The names of the columns. A click sorts, and the lines between them can be moved.</summary>
public sealed partial class FileHead : Grid
{
    private readonly FileCells cells = new();
    private readonly List<(FileColumn Column, FontIcon Arrow, Button Button)> heads = [];

    public FileHead()
    {
        Height = 28;
        BorderThickness = new Thickness(0, 0, 0, 1);
        Children.Add(cells);
    }

    public event Action<FileColumn>? Clicked;
    /// <summary>A column was made wider or narrower.</summary>
    public event Action? Sized;
    /// <summary>How wide a column has to be for all that is in it.</summary>
    public Func<int, double>? Fits { get; set; }

    public FileColumns Columns
    {
        set
        {
            cells.Columns = value;
            cells.Children.Clear();
            heads.Clear();
            foreach (var (at, (column, title)) in FileColumns.All.Index())
            {
                var arrow = new FontIcon { FontSize = 7, Glyph = "\uE70E", VerticalAlignment = VerticalAlignment.Top, HorizontalAlignment = HorizontalAlignment.Center, Margin = new Thickness(0, 2, 0, 0), Visibility = Visibility.Collapsed, IsHitTestVisible = false };
                var button = new Button { Content = new TextBlock { Text = title, FontSize = 12, TextTrimming = TextTrimming.CharacterEllipsis }, HorizontalAlignment = HorizontalAlignment.Stretch, VerticalAlignment = VerticalAlignment.Stretch, HorizontalContentAlignment = column == FileColumn.Size ? HorizontalAlignment.Right : HorizontalAlignment.Left, Style = Controls.Paint.Style("QuietButton"), CornerRadius = default, Padding = new Thickness(at == 0 ? 6 : 8, 0, 8, 2), IsTabStop = false };
                AutomationProperties.SetName(button, $"Sort by {title.ToLowerInvariant()}");
                button.Click += (_, _) => Clicked?.Invoke(column);
                var line = new Border { Width = 1, Margin = new Thickness(0, 5, 0, 5), HorizontalAlignment = HorizontalAlignment.Right, Style = Controls.Paint.Style("FileLine"), IsHitTestVisible = false };
                var grip = new Grip(() => cells.Children[at].ActualSize.X, width => value.Set(at, width), () => { if (Fits is { } fits) value.Set(at, fits(at)); }, () => Sized?.Invoke());
                cells.Children.Add(new Grid { Children = { button, arrow, line, grip } });
                heads.Add((column, arrow, button));
            }
        }
    }

    public void Show(FileOrder order)
    {
        foreach (var (column, arrow, button) in heads)
        {
            (arrow.Visibility, arrow.Glyph) = (column == order.By ? Visibility.Visible : Visibility.Collapsed, order.IsDown ? "\uE70D" : "\uE70E");
            AutomationProperties.SetItemStatus(button, column == order.By ? order.IsDown ? "Descending" : "Ascending" : "");
        }
    }
}
